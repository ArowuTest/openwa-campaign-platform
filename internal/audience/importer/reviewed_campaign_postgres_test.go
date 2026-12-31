package importer

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"campaign-platform/internal/campaign"
	"campaign-platform/internal/commercial"
	"campaign-platform/internal/delivery"
	"campaign-platform/internal/dispatch"
	"campaign-platform/internal/execution"
	"campaign-platform/internal/jobs"
	"campaign-platform/internal/message"
	"campaign-platform/internal/operations"
	"campaign-platform/internal/orchestration"
	"campaign-platform/internal/outbox"
	postgresrepo "campaign-platform/internal/persistence/postgres"
	"campaign-platform/internal/segment"
	"campaign-platform/internal/testmessage"
	"errors"
)

func approveReviewedCampaign(t *testing.T, ctx context.Context, db *sql.DB, service *campaign.Service, c *campaign.Campaign, maker, checker string, transition func(campaign.TransitionInput)) {
	t.Helper()
	messages := message.NewService(&message.PostgreSQLRepository{DB: db})
	msg, err := messages.CreateDraft(ctx, message.Input{CampaignID: c.ID, Type: message.TypeText, Body: "Offline QA for " + c.Name, CreatedBy: maker, IdempotencyKey: "qa-message-" + c.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := messages.Approve(ctx, msg.ID, maker, msg.ContentHash); err == nil {
		t.Fatal("message self approval")
	}
	msg, err = messages.Approve(ctx, msg.ID, checker, msg.ContentHash)
	if err != nil {
		t.Fatal(err)
	}
	transition(campaign.TransitionInput{Action: campaign.ActionSubmitMessage, ActorID: maker, MessageVersionID: msg.ID, MessageContentHash: msg.ContentHash})
	transition(campaign.TransitionInput{Action: campaign.ActionApproveMessage, ActorID: checker})
	finance := &commercial.Service{Store: &postgresrepo.CommercialRepository{DB: db}}
	service.WithCommercialApprovals(finance)
	paid := time.Now().UTC().Add(-time.Minute)
	n := c.MaximumUniqueRecipients
	record, err := finance.CreateDraft(ctx, commercial.Record{
		CampaignID:         c.ID,
		OrganisationID:     c.OrganisationID,
		QuotationReference: "QA-Q-" + c.ID,
		InvoiceReference:   "QA-I-" + c.ID,
		Currency:           "NGN",
		ApprovedRecipients: n,
		UnitPriceMinor:     50,
		TotalAmountMinor:   50 * n,
		PaymentReference:   "QA-P-" + c.ID,
		PaymentReceivedAt:  &paid,
	}, maker, "Synthetic offline quote")
	if err != nil {
		t.Fatal(err)
	}
	record, err = finance.Submit(ctx, record.ID, record.Version, maker, "Synthetic payment evidence")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := finance.Decide(ctx, record.ID, record.Version, true, maker, "Invalid self approval"); err == nil {
		t.Fatal("commercial self approval")
	}
	record, err = finance.Decide(ctx, record.ID, record.Version, true, checker, "Verified synthetic entitlement")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := finance.ValidateCampaignApproval(ctx, c.ID, c.OrganisationID, n+1); err == nil {
		t.Fatal("excess entitlement accepted")
	}
	transition(campaign.TransitionInput{Action: campaign.ActionApproveCommercial, ActorID: checker})
	transition(campaign.TransitionInput{Action: campaign.ActionRequestFinalApproval, ActorID: maker})
	if _, err := service.Transition(ctx, c.ID, campaign.TransitionInput{Action: campaign.ActionApproveFinal, ActorID: maker, ExpectedVersion: c.Version}); err == nil {
		t.Fatal("campaign self approval")
	}
	transition(campaign.TransitionInput{Action: campaign.ActionApproveFinal, ActorID: checker})
	if c.Status != campaign.StatusScheduled || c.FinalApprovedBy != checker || c.CommercialApprovalID != record.ID || c.MessageVersionID != msg.ID || c.MessageContentHash != msg.ContentHash || c.EligibleAudienceCount != n {
		t.Fatal("scheduled campaign evidence mismatch")
	}
	t.Logf("%s scheduled for %d after independent message, commercial and final approvals", c.Name, n)
}

// Only synthetic route, reservation and controlled test evidence are supplied.
// Evaluate them with the same pilot admission rules as a real campaign.
func offlinePilot(c campaign.Campaign) func(context.Context, campaign.Campaign) error {
	tr := c.Transport
	route := execution.PoolRoute{
		SenderPoolID:              tr.SenderPoolID,
		GatewayPoolID:             tr.GatewayPoolID,
		Provider:                  string(tr.Provider),
		Engine:                    string(tr.Engine),
		ProviderAdapterVersion:    tr.AdapterVersion,
		ProviderDefinitionID:      tr.ProviderDefinitionID,
		ProviderDefinitionVersion: tr.ProviderDefinitionVersion,
		GatewayPoolVersion:        tr.GatewayPoolVersion,
		AllocationWeight:          100,
		MaximumRecipients:         c.MaximumUniqueRecipients,
		ReservedMessagesPerMinute: 1,
		ReservedHourlyUnits:       c.MaximumUniqueRecipients,
		ReservedDailyUnits:        c.MaximumUniqueRecipients,
	}
	plan := execution.RoutingPlan{
		ID:                      "offline-plan-" + c.ID,
		CampaignID:              c.ID,
		Version:                 1,
		DistributionMode:        execution.DistributionWeighted,
		RoutingPolicyVersion:    tr.RoutingPolicyVersion,
		CapacityEvidenceVersion: tr.CapacityEvidenceVersion,
		PacingPolicyVersion:     "offline",
		FallbackMode:            "NONE",
		Routes:                  []execution.PoolRoute{route},
	}
	reservation := execution.CapacityReservation{
		ID:                        "offline-reservation-" + c.ID,
		CampaignID:                c.ID,
		RoutingPlanID:             plan.ID,
		SenderPoolID:              tr.SenderPoolID,
		ReservationStart:          *c.RequestedStartAt,
		ReservationEnd:            *c.CompletionDeadlineAt,
		ReservedMessagesPerMinute: 1,
		ReservedHourlyUnits:       c.MaximumUniqueRecipients,
		ReservedDailyUnits:        c.MaximumUniqueRecipients,
		Status:                    "HELD",
		FencingVersion:            1,
	}
	send := testmessage.Send{
		ID:                        "offline-test-" + c.ID,
		CampaignID:                c.ID,
		MessageVersionID:          c.MessageVersionID,
		MessageContentHash:        c.MessageContentHash,
		GatewayPoolID:             tr.GatewayPoolID,
		GatewayPoolVersion:        tr.GatewayPoolVersion,
		SenderPoolID:              tr.SenderPoolID,
		Provider:                  route.Provider,
		Engine:                    route.Engine,
		ProviderAdapterVersion:    tr.AdapterVersion,
		ProviderDefinitionID:      tr.ProviderDefinitionID,
		ProviderDefinitionVersion: tr.ProviderDefinitionVersion,
		SenderSessionID:           "offline-session",
		RouteReference:            plan.ID,
		Status:                    testmessage.SendAccepted,
	}
	return func(_ context.Context, actual campaign.Campaign) error {
		_, err := execution.EvaluateDayOnePilotAdmission(actual, []testmessage.Send{send}, plan, []execution.CapacityReservation{reservation})
		return err
	}
}

type offlineReviewedGateway struct {
	c     campaign.Campaign
	body  string
	at    time.Time
	calls map[string]int
}

func (g *offlineReviewedGateway) Load(_ context.Context, r delivery.Recipient) (dispatch.Material, error) {
	tr := g.c.Transport
	return dispatch.Material{
		Provider:                    string(tr.Provider),
		Engine:                      string(tr.Engine),
		GatewayPoolID:               tr.GatewayPoolID,
		GatewayPoolVersion:          tr.GatewayPoolVersion,
		GatewayAdapterVersion:       tr.AdapterVersion,
		GatewayNodeID:               "offline-node",
		GatewayNodeVersion:          1,
		SessionID:                   "offline-session",
		SessionLeaseVersion:         1,
		SessionConfigurationVersion: 1,
		AuthorityExpiresAt:          g.at.Add(time.Hour),
		RouteReference:              g.c.ID + ":" + r.ID,
		RecipientE164:               "+447700900000",
		MessageType:                 "text",
		Body:                        g.body,
	}, nil
}
func (g *offlineReviewedGateway) Preflight(_ context.Context, r dispatch.GatewayRequest) error {
	if r.Body != g.body || r.IdempotencyKey == "" || r.GatewayPoolID != g.c.Transport.GatewayPoolID {
		return errors.New("unexpected offline material")
	}
	return nil
}
func (g *offlineReviewedGateway) Send(context.Context, dispatch.GatewayRequest) (dispatch.GatewayResult, error) {
	return dispatch.GatewayResult{}, errors.New("unprepared submission")
}
func (g *offlineReviewedGateway) SendPrepared(_ context.Context, r dispatch.GatewayRequest) (dispatch.GatewayResult, error) {
	g.calls[r.IdempotencyKey]++
	return dispatch.GatewayResult{Accepted: true, ProviderMessageID: "offline-" + r.IdempotencyKey, AcceptedAt: g.at}, nil
}

func simulateReviewedDispatch(t *testing.T, ctx context.Context, db *sql.DB, service *campaign.Service, c campaign.Campaign, want map[string]bool) func() {
	t.Helper()
	at := c.RequestedStartAt.Add(time.Second)
	clock := func() time.Time { return at }
	store := &orchestration.PostgreSQLStore{DB: db}
	release := &orchestration.ReleaseService{
		Campaigns:           service,
		Organisations:       &postgresrepo.OrganisationRepository{DB: db},
		CommercialApprovals: &commercial.Service{Store: &postgresrepo.CommercialRepository{DB: db}},
		Snapshots:           &segment.PostgreSQLStore{DB: db},
		Store:               store,
		Eligibility:         orchestration.SQLFinalEligibilityChecker{},
		PilotAdmission:      offlinePilot(c),
		BatchSize:           5,
		Clock:               clock,
	}
	n := len(want)
	first, err := release.ReleaseGuarded(ctx, c.ID, c.Version)
	if err != nil || first.Authorised != n || first.OutboxCreated != n {
		t.Fatalf("release %+v: %v", first, err)
	}
	replay, err := release.ReleaseGuarded(ctx, c.ID, c.Version)
	if err != nil || replay.Existing != n || replay.OutboxCreated != 0 || replay.Authorised != 0 {
		t.Fatalf("release replay %+v: %v", replay, err)
	}
	recipients, err := store.ListRecipients(ctx, c.ID, "", "", 100)
	if err != nil || len(recipients) != n {
		t.Fatalf("recipients %d: %v", len(recipients), err)
	}
	msg, err := message.NewService(&message.PostgreSQLRepository{DB: db}).Get(ctx, c.MessageVersionID)
	if err != nil || msg.ContentHash != c.MessageContentHash || msg.CampaignID != c.ID || msg.Status != "APPROVED" {
		t.Fatalf("message evidence: %v", err)
	}
	gateway := &offlineReviewedGateway{c: c, body: msg.Body, at: at, calls: map[string]int{}}
	ledger := delivery.NewService(&delivery.PostgreSQLRepository{DB: db})
	handler := &dispatch.Handler{Ledger: ledger, Materials: gateway, Gateway: gateway, Eligibility: &dispatch.PostgreSQLFinalEligibility{DB: db}, Clock: clock}
	queue := jobs.NewMemoryRepository()
	records := &outbox.PostgreSQLRepository{DB: db}
	publisher := &outbox.Publisher{Outbox: records, Jobs: jobs.NewService(queue), Clock: clock}
	run := func(r delivery.Recipient, status delivery.Status, calls int) {
		t.Helper()
		key, err := delivery.NewIdempotencyKey(c.ID, r.ContactID, msg.ID)
		if err != nil || r.IdempotencyKey != key || !want[r.ContactID] || r.CampaignID != c.ID || r.MessageVersionID != msg.ID {
			t.Fatal("recipient identity mismatch")
		}
		job := publishReviewedRecipient(t, ctx, db, publisher, queue, r, at)
		for i := 1; i <= 2; i++ {
			job.AttemptCount = i
			if err := handler.Handle(ctx, job); err != nil {
				t.Fatal(err)
			}
		}
		got, err := ledger.Get(ctx, r.ID)
		if calls == 0 && got.LastErrorCode != "CONSENT_REVIEW_INVALID" {
			t.Fatalf("lost revocation reason: %q", got.LastErrorCode)
		}
		if err := queue.Complete(ctx, job.ID, job.LeaseOwner, job.LeaseVersion, at); err != nil {
			t.Fatal(err)
		}
		if err != nil || got.Status != status || gateway.calls[key] != calls || got.AttemptCount != calls {
			t.Fatalf("ledger %s reason=%s calls=%d attempts=%d err=%v", got.Status, got.LastErrorCode, gateway.calls[key], got.AttemptCount, err)
		}
	}
	for _, r := range recipients[1:] {
		run(r, delivery.StatusGatewayAccepted, 1)
	}
	return func() {
		run(recipients[0], delivery.StatusSuppressedBeforeSend, 0)
		if len(gateway.calls) != n-1 {
			t.Fatal("gateway cardinality")
		}
		report, err := (&operations.PostgreSQLRepository{DB: db}).CampaignReport(ctx, c.ID, at)
		if err != nil {
			t.Fatal(err)
		}
		if report.Delivery["gatewayAccepted"] != int64(n-1) || report.Audience["suppressed"] != 1 ||
			report.Delivery["delivered"] != 0 || report.Delivery["read"] != 0 {
			t.Fatalf("report disagrees with simulated dispatch: delivery=%v audience=%v", report.Delivery, report.Audience)
		}
		t.Logf("%s: %d accepted once, one suppressed after review revocation", c.Name, n-1)
	}
}

// Lease only the current fixture row. A global claim would consume other QA runs.
func publishReviewedRecipient(t *testing.T, ctx context.Context, db *sql.DB, p *outbox.Publisher, q *jobs.MemoryRepository, r delivery.Recipient, at time.Time) jobs.Job {
	t.Helper()
	var id string
	err := db.QueryRowContext(ctx, `UPDATE transactional_outbox
SET status='PROCESSING',lease_owner='offline-review',lease_version=lease_version+1,lease_expires_at=$3,attempt_count=attempt_count+1
WHERE aggregate_id=$1 AND deduplication_key=$2 AND status='PENDING' AND event_type='CAMPAIGN_RECIPIENT_AUTHORISED' RETURNING id`, r.ID, "dispatch:"+r.IdempotencyKey, at.Add(time.Minute)).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	record, err := p.Outbox.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := p.Publish(ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Outbox.Complete(ctx, id, record.LeaseOwner, record.LeaseVersion, at); err != nil {
		t.Fatal(err)
	}
	claimed, err := q.Claim(ctx, "offline-review", at, time.Minute, 2, []string{dispatch.JobType})
	if err != nil || len(claimed) != 1 || claimed[0].DedupKey != record.DedupKey {
		t.Fatalf("claimed %d jobs: %v", len(claimed), err)
	}
	return claimed[0]
}

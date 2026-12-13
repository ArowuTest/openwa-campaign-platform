package postgres

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"campaign-platform/internal/consent"
	_ "campaign-platform/internal/persistence/database"
)

func TestPostgreSQLReviewApprovalProvisionsImmutablePurpose(t *testing.T) {
	dsn := os.Getenv("POSTGRES_CONSENT_REVIEW_DATABASE_URL")
	if dsn == "" {
		t.Skip("POSTGRES_CONSENT_REVIEW_DATABASE_URL is not set")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	var maker, checker, org string
	if err = db.QueryRowContext(ctx, "SELECT gen_random_uuid()::text,gen_random_uuid()::text,gen_random_uuid()::text").Scan(&maker, &checker, &org); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, actor := range []string{maker, checker} {
		exec("INSERT INTO internal_users(id,email,display_name,status,mfa_required) VALUES($1::uuid,$2,'Purpose acceptance fixture','DISABLED',false)", actor, "purpose-approval-"+actor+"@internal.invalid")
	}
	exec("INSERT INTO organisations(id,legal_name,status) VALUES($1::uuid,$2,'ACTIVE')", org, "Purpose approval "+org)
	service := consent.NewService(&ConsentRepository{DB: db}).WithOrganisationReader(&OrganisationRepository{DB: db})
	catalogue := &ConsentPurposeRepository{DB: db}
	input := consent.CreateInput{OrganisationID: org, Scope: consent.ReviewScopeSource, SourceSystem: "synthetic-source", Name: "Purpose review", PurposeDescription: "Synthetic event notices", PurposeCode: "QA_NOTICE", Channel: "WHATSAPP", ConsentSource: "Synthetic form", CollectionMethod: "Explicit opt-in", ControllerRole: "Controller", WordingVersion: "v1", ExactConsentWording: "I agree to synthetic event notices.", PrivacyNoticeVersion: "v1", PermittedMessageCategory: "EVENT", PermittedCountries: []string{"NG"}, PrivacyNoticeReviewed: true, OptOutProcessReviewed: true, SampleRecordsReviewed: true, SampleReviewNotes: "Checked minimised synthetic sample.", ExternalEvidenceReferences: []consent.ExternalEvidenceReference{{Reference: "qa-evidence", SHA256Checksum: strings.Repeat("a", 64)}}, CreatedBy: maker}
	count := func(review string, want int) {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM consent_purposes WHERE consent_review_id=$1::uuid", review).Scan(&n); err != nil || n != want {
			t.Fatalf("purpose count=%d want=%d err=%v", n, want, err)
		}
	}
	list := func(review string, activeOnly bool) []consent.Purpose {
		t.Helper()
		p, err := catalogue.ListPurposePage(ctx, org, review, activeOnly, 10, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	submit := func(r consent.Review) consent.Review {
		t.Helper()
		r, err := service.Submit(ctx, r.ID, consent.SubmitInput{ActorID: maker, ExpectedVersion: r.Version, Reason: "Submit synthetic reviewed evidence"})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	approve := func(r consent.Review) consent.Review {
		t.Helper()
		expiry := time.Now().Add(24 * time.Hour)
		d := consent.DecisionInput{ReviewerID: checker, Decision: consent.StatusApproved, ExpectedVersion: r.Version, ExpiresAt: &expiry, Reason: "Independent synthetic approval"}
		r, err := service.Decide(ctx, r.ID, d)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	draft, err := service.Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	count(draft.ID, 0)
	pending := submit(draft)
	count(pending.ID, 0)
	expiry := time.Now().Add(time.Hour)
	if _, err = service.Decide(ctx, pending.ID, consent.DecisionInput{ReviewerID: maker, Decision: consent.StatusApproved, ExpectedVersion: pending.Version, ExpiresAt: &expiry, Reason: "Maker must not approve"}); !errors.Is(err, consent.ErrIndependentReviewer) {
		t.Fatalf("maker err=%v", err)
	}
	count(pending.ID, 0)
	approved := approve(pending)
	count(approved.ID, 1)
	purposes := list(approved.ID, true)
	if len(purposes) != 1 {
		t.Fatalf("active purposes=%d", len(purposes))
	}
	first := purposes[0]
	if first.Code != input.PurposeCode || first.WordingVersion != input.WordingVersion || first.Channel != "WHATSAPP" || first.ConsentReviewID != approved.ID || first.OrganisationID != org || first.PermittedMessageCategory != "EVENT" || first.Description != input.PurposeDescription {
		t.Fatalf("purpose projection mismatch: %+v", first)
	}
	var evidenceID string
	if err = db.QueryRowContext(ctx, "SELECT evidence->>'purposeId' FROM consent_review_events WHERE consent_review_id=$1::uuid AND event_type='APPROVED'", approved.ID).Scan(&evidenceID); err != nil || evidenceID != first.ID {
		t.Fatalf("approval event purpose=%q err=%v", evidenceID, err)
	}
	// Same version approval cannot duplicate the purpose.
	if _, err = service.Decide(ctx, approved.ID, consent.DecisionInput{ReviewerID: checker, Decision: consent.StatusApproved, ExpectedVersion: pending.Version, ExpiresAt: &expiry, Reason: "Replay must not duplicate"}); err == nil {
		t.Fatal("stale decision accepted")
	}
	count(approved.ID, 1)
	// Independently reviewed second source can use the same wording without
	// rebinding the prior purpose. Same-code renewal likewise has a new ID.
	other := input
	other.SourceSystem = "second-source"
	other.Name = "Second source"
	secondDraft, err := service.Create(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	second := approve(submit(secondDraft))
	p2 := list(second.ID, true)
	if len(p2) != 1 || p2[0].ID == first.ID {
		t.Fatal("second source reused historical purpose")
	}
	revision := input
	revision.RevisionReason = "Renew review using unchanged wording"
	revision.Name = "Renewed review"
	next, err := service.CreateRevision(ctx, approved.ID, approved.Version, revision)
	if err != nil {
		t.Fatal(err)
	}
	count(next.ID, 0)
	if len(list(approved.ID, true)) != 0 {
		t.Fatal("superseded purpose remained active")
	}
	old, err := catalogue.GetPurpose(ctx, first.ID)
	if err != nil || old.Active || old.ConsentReviewID != approved.ID {
		t.Fatalf("historical purpose changed: %+v %v", old, err)
	}
	renewed := approve(submit(next))
	p3 := list(renewed.ID, true)
	if len(p3) != 1 || p3[0].ID == first.ID || p3[0].ID == p2[0].ID {
		t.Fatal("renewed review reused purpose")
	}
	revoked, err := service.Revoke(ctx, renewed.ID, consent.RevokeInput{ActorID: checker, ExpectedVersion: renewed.Version, Reason: "Withdraw synthetic approval"})
	if err != nil || revoked.Status != consent.StatusRevoked {
		t.Fatalf("revocation=%v", err)
	}
	if len(list(renewed.ID, true)) != 0 || len(list(renewed.ID, false)) != 1 {
		t.Fatal("revocation lost history or left active purpose")
	}
	// Expiry is time-based even without an explicit status transition.
	exec("UPDATE consent_reviews SET expires_at=now()-interval '1 second' WHERE id=$1::uuid", second.ID)
	if len(list(second.ID, true)) != 0 {
		t.Fatal("expired review purpose remains selectable")
	}
	expired, err := catalogue.GetPurpose(ctx, p2[0].ID)
	if err != nil || expired.Active {
		t.Fatalf("expired purpose still active: %+v %v", expired, err)
	}
	rejectedDraft, err := service.Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	rejectedPending := submit(rejectedDraft)
	rejected, err := service.Decide(ctx, rejectedPending.ID, consent.DecisionInput{ReviewerID: checker, Decision: consent.StatusRejected, ExpectedVersion: rejectedPending.Version, Reason: "Synthetic evidence rejected"})
	if err != nil || rejected.Status != consent.StatusRejected {
		t.Fatalf("rejection=%v", err)
	}
	count(rejected.ID, 0)

	// A conflicting pre-existing identity is deliberately not rebound,
	// overwritten or activated. An insertion failure must roll back the
	// consent decision and approval event as well as the purpose creation.
	conflictingDraft, err := service.Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	conflicting := submit(conflictingDraft)
	exec("INSERT INTO consent_purposes(organisation_id,consent_review_id,code,name,channel,wording_version,active) VALUES($1::uuid,$2::uuid,$3,'Legacy conflict fixture','WHATSAPP',$4,false)", org, conflicting.ID, input.PurposeCode, input.WordingVersion)
	if _, err = service.Decide(ctx, conflicting.ID, consent.DecisionInput{ReviewerID: checker, Decision: consent.StatusApproved, ExpectedVersion: conflicting.Version, ExpiresAt: &expiry, Reason: "Synthetic conflicting projection"}); err == nil {
		t.Fatal("conflicting purpose approval succeeded")
	}
	unchanged, err := service.Get(ctx, conflicting.ID)
	if err != nil || unchanged.Status != consent.StatusPending || unchanged.Version != conflicting.Version {
		t.Fatalf("approval failed non-atomically: %+v %v", unchanged, err)
	}
	count(conflicting.ID, 1)
	if len(list(conflicting.ID, true)) != 0 {
		t.Fatal("conflicting purpose became active")
	}
	var approvalEvents int
	if err = db.QueryRowContext(ctx, "SELECT count(*) FROM consent_review_events WHERE consent_review_id=$1::uuid AND event_type LIKE 'APPROVED%'", conflicting.ID).Scan(&approvalEvents); err != nil || approvalEvents != 0 {
		t.Fatalf("partial approval events=%d err=%v", approvalEvents, err)
	}
}

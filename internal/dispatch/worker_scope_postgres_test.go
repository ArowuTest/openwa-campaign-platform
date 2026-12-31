package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"campaign-platform/internal/commercial"
	postgresrepo "campaign-platform/internal/persistence/postgres"
)

func TestPostgreSQLWorkerConsentScope(t *testing.T) {
	dsn := os.Getenv("POSTGRES_WORKER_SCOPE_DATABASE_URL")
	if dsn == "" {
		t.Skip("POSTGRES_WORKER_SCOPE_DATABASE_URL is not set")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/openwa_worker_20261229" {
		t.Fatal("requires dedicated loopback worker database")
	}
	owner, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	f := seedFinalEligibilityFixture(t, ctx, owner)
	query := u.Query()
	query.Set("options", "-crole=campaign_campaign_worker")
	u.RawQuery = query.Encode()
	worker, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	var limited bool
	if err := worker.QueryRowContext(ctx, `SELECT current_user='campaign_campaign_worker' AND NOT has_column_privilege(current_user,'audience_imports','object_key','SELECT') AND NOT has_column_privilege(current_user,'audience_imports','source_system','UPDATE') AND NOT has_column_privilege(current_user,'consent_purposes','active','UPDATE')`).Scan(&limited); err != nil || !limited {
		t.Fatalf("worker scope: %v", err)
	}
	gate := &PostgreSQLFinalEligibility{DB: worker}
	authority := &postgresrepo.CampaignAuthority{DB: worker}
	var reviewID string
	if err := owner.QueryRowContext(ctx, `SELECT consent_review_id FROM campaigns WHERE id=$1`, f.CampaignID).Scan(&reviewID); err != nil {
		t.Fatal(err)
	}
	if err := authority.ValidateCampaignReview(ctx, reviewID, f.CampaignID, f.OrganisationID, "WHATSAPP", f.AsOf); err != nil {
		t.Fatal(err)
	}
	if _, err := authority.ValidateCampaignApproval(ctx, f.CampaignID, f.OrganisationID, 1); !errors.Is(err, commercial.ErrNotFound) {
		t.Fatalf("missing approval: %v", err)
	}
	var approval string
	if err := owner.QueryRowContext(ctx, `INSERT INTO campaign_commercial_approvals
 (id,campaign_id,organisation_id,quotation_reference,invoice_reference,currency,approved_recipients,unit_price_minor,management_fee_minor,total_amount_minor,payment_reference,payment_received_at,status,version,reason,created_at,updated_at)
 VALUES(gen_random_uuid(),$1,$2,'qa','qa','NGN',1,10,0,10,'offline',now()-interval '1 minute','APPROVED',1,'offline test',now(),now()) RETURNING id`, f.CampaignID, f.OrganisationID).Scan(&approval); err != nil {
		t.Fatal(err)
	}
	if id, err := authority.ValidateCampaignApproval(ctx, f.CampaignID, f.OrganisationID, 1); err != nil || id != approval {
		t.Fatalf("worker approval %v", err)
	}
	if _, err := authority.ValidateCampaignApproval(ctx, f.CampaignID, f.OrganisationID, 2); !errors.Is(err, commercial.ErrNotApproved) {
		t.Fatalf("excess entitlement: %v", err)
	}
	decision, err := gate.Check(ctx, f.Recipient, f.AsOf)
	if err != nil || !decision.Eligible {
		t.Errorf("worker eligibility: %+v %v", decision, err)
	}
	if _, err := (&postgresrepo.CampaignRepository{DB: worker}).Get(ctx, f.CampaignID); err != nil {
		t.Errorf("campaign read: %v", err)
	}
	if _, err := (&postgresrepo.ConsentPurposeRepository{DB: worker}).GetPurpose(ctx, f.PurposeID); err != nil {
		t.Errorf("purpose read: %v", err)
	}
	if _, err := owner.ExecContext(ctx, `UPDATE consent_purposes SET active=false WHERE id=$1`, f.PurposeID); err != nil {
		t.Fatal(err)
	}
	decision, err = gate.Check(ctx, f.Recipient, f.AsOf)
	if err != nil || decision.Eligible || decision.Reason != "CONSENT_REVIEW_INVALID" {
		t.Errorf("inactive purpose: %+v %v", decision, err)
	}
}

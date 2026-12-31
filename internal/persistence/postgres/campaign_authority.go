package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"campaign-platform/internal/commercial"
	"campaign-platform/internal/consent"
)

// CampaignAuthority reads execution evidence without loading consent
// documents, invoice details or pricing.
type CampaignAuthority struct{ DB *sql.DB }

func (a *CampaignAuthority) Get(ctx context.Context, id string) (consent.Review, error) {
	var r consent.Review
	var scope, status string
	var expiry, revoked sql.NullTime
	err := a.DB.QueryRowContext(ctx, `SELECT id::text,organisation_id::text,review_scope,coalesce(campaign_id::text,''),
 channel,wording_version,coalesce(permitted_purpose_code,''),status,expires_at,revoked_at,coalesce(superseded_by_id::text,'')
 FROM consent_reviews WHERE id=$1::uuid`, id).Scan(&r.ID, &r.OrganisationID, &scope, &r.CampaignID, &r.Channel, &r.WordingVersion, &r.PurposeCode, &status, &expiry, &revoked, &r.SupersededByID)
	if errors.Is(err, sql.ErrNoRows) {
		return consent.Review{}, consent.ErrNotFound
	}
	if err != nil {
		return consent.Review{}, err
	}
	r.Scope = consent.ReviewScope(scope)
	r.Status = consent.ReviewStatus(status)
	if expiry.Valid {
		r.ExpiresAt = &expiry.Time
	}
	if revoked.Valid {
		r.RevokedAt = &revoked.Time
	}
	return r, nil
}

func (a *CampaignAuthority) ValidateCampaignReview(ctx context.Context, id, campaignID, org, channel string, at time.Time) error {
	r, err := a.Get(ctx, id)
	if err != nil {
		return err
	}
	return r.ValidateForCampaign(campaignID, org, channel, at)
}

func (a *CampaignAuthority) ValidateCampaignApproval(ctx context.Context, campaignID, org string, maximum int64) (string, error) {
	var r commercial.Record
	var status string
	var paid sql.NullTime
	err := a.DB.QueryRowContext(ctx, `SELECT id::text,organisation_id::text,status,approved_recipients,
 coalesce(payment_reference,''),payment_received_at FROM campaign_commercial_approvals
 WHERE campaign_id=$1::uuid`, campaignID).Scan(&r.ID, &r.OrganisationID, &status, &r.ApprovedRecipients, &r.PaymentReference, &paid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", commercial.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	r.Status = commercial.Status(status)
	if paid.Valid {
		r.PaymentReceivedAt = &paid.Time
	}
	return r.ValidateForCampaign(org, maximum, time.Now().UTC())
}

package importer

import (
	"context"
	"database/sql"
	"time"
)

// The same persisted authority check is used at intake, import approval and
// merge. Blank purpose codes are tolerated only for legacy reviews; newly
// approved reviews have a code and a review-bound purpose.
func validImportConsentBasis(ctx context.Context, tx *sql.Tx, organisationID, reviewID, purposeID, channel, wording, source string, now time.Time) (bool, error) {
	var valid bool
	err := tx.QueryRowContext(ctx, `
SELECT EXISTS (
 SELECT 1 FROM consent_reviews cr
 JOIN organisations o ON o.id=cr.organisation_id AND o.status='ACTIVE'
 JOIN consent_purposes cp ON cp.consent_review_id=cr.id AND cp.organisation_id=cr.organisation_id
 WHERE cr.id=$2::uuid AND cr.organisation_id=$1::uuid AND cr.status='APPROVED'
 AND cr.expires_at>$7 AND cp.id=$3::uuid AND cp.active
 AND upper(cr.channel)=$4 AND upper(cp.channel)=$4
 AND cr.wording_version=$5 AND cp.wording_version=$5
 AND (nullif(btrim(cr.permitted_purpose_code),'') IS NULL OR cp.code=cr.permitted_purpose_code)
 AND (cr.review_scope<>'SOURCE' OR
      (nullif(btrim(cr.source_system),'') IS NOT NULL AND btrim(cr.source_system)=btrim($6)))
)`, organisationID, reviewID, purposeID, channel, wording, source, now.UTC()).Scan(&valid)
	return valid, err
}

BEGIN;

-- Purpose identity remains immutable per approved consent review. A renewed
-- or differently scoped review must never rebind historical consent grants.
ALTER TABLE consent_purposes DROP CONSTRAINT consent_purposes_organisation_id_code_wording_version_key;

CREATE UNIQUE INDEX consent_purposes_unbound_identity_uq
  ON consent_purposes (organisation_id,code,wording_version)
  WHERE consent_review_id IS NULL;
CREATE UNIQUE INDEX consent_purposes_review_identity_uq
  ON consent_purposes (organisation_id,code,wording_version,consent_review_id)
  WHERE consent_review_id IS NOT NULL;
CREATE INDEX consent_purposes_review_idx ON consent_purposes(consent_review_id)
  WHERE consent_review_id IS NOT NULL;

-- No historical review or consent grant is rewritten or auto-approved.
COMMIT;

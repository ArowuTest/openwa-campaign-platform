BEGIN;
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname='campaign_campaign_worker') THEN
    -- Campaign reads the frozen audience count and hash, never its raw definition.
    GRANT SELECT (id,snapshot_hash,eligible_count) ON public.audience_snapshots TO campaign_campaign_worker;
    GRANT SELECT (id,organisation_id,consent_review_id,code,name,description,channel,wording_version,
                  permitted_message_category,expires_after_days,active,created_at,updated_at)
      ON public.consent_purposes TO campaign_campaign_worker;
    -- Final eligibility checks source provenance without exposing uploaded objects.
    GRANT SELECT (id,organisation_id,purpose_id,consent_review_id,wording_version,channel,status,source_system)
      ON public.audience_imports TO campaign_campaign_worker;
    GRANT SELECT (id,campaign_id,organisation_id,status,approved_recipients,payment_reference,payment_received_at)
      ON public.campaign_commercial_approvals TO campaign_campaign_worker;
  END IF;
END $$;
COMMIT;

BEGIN;
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname='campaign_campaign_worker') THEN
    GRANT SELECT ON public.sender_pacing_policies TO campaign_campaign_worker;
  END IF;
END $$;
COMMIT;

BEGIN;
ALTER TABLE internal_user_credentials
 ADD COLUMN IF NOT EXISTS setup_expires_at timestamptz,
 ADD COLUMN IF NOT EXISTS setup_digest bytea,
 ADD COLUMN IF NOT EXISTS setup_deadline timestamptz;
-- Old invitations may have had their enrolment keys disclosed. Require reissue.
UPDATE internal_user_credentials c SET setup_expires_at=now()
FROM internal_users u WHERE u.id=c.user_id AND (u.status='INVITED' OR (u.created_by IS NOT NULL AND u.created_by<>u.id))
AND u.last_login_at IS NULL AND c.setup_expires_at IS NULL;
COMMIT;

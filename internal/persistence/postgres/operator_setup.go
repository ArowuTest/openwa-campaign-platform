package postgres

import (
	"campaign-platform/internal/identity"
	"context"
	"database/sql"
	"time"
)

func invalidateAccess(ctx context.Context, tx *sql.Tx, id string, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `UPDATE internal_user_sessions SET revoked_at=$2,revoke_reason='operator credential change' WHERE user_id=$1::uuid AND revoked_at IS NULL`, id, now); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE internal_mfa_challenges SET used_at=$2 WHERE user_id=$1::uuid AND used_at IS NULL`, id, now)
	return err
}

func (r *IdentityRepository) StartSetup(ctx context.Context, u identity.User, digest []byte, secret string, deadline, now time.Time) error {
	sealed, err := r.Secrets.Seal("identity:totp:"+u.ID, secret)
	if err != nil {
		return err
	}
	res, err := r.DB.ExecContext(ctx, `UPDATE internal_user_credentials c SET setup_digest=$2,setup_deadline=$3,totp_secret_ciphertext=$4,updated_at=$5
 FROM internal_users u WHERE c.user_id=$1::uuid AND u.id=c.user_id AND u.status IN ('INVITED','ACTIVE')
 AND c.password_hash=$6 AND c.setup_expires_at>$5 AND (c.locked_until IS NULL OR c.locked_until<=$5)`, u.ID, digest, deadline, sealed, now, u.PasswordHash)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return identity.ErrAccountConflict
	}
	return nil
}

func (r *IdentityRepository) CommitSetup(ctx context.Context, u identity.User, hash string, now time.Time) error {
	tx, err := r.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE internal_users SET status='ACTIVE',mfa_required=true,version=version+1,updated_by=id,updated_at=$2 WHERE id=$1::uuid AND status IN ('INVITED','ACTIVE')`, u.ID, now)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return identity.ErrAccountConflict
	}
	res, err = tx.ExecContext(ctx, `UPDATE internal_user_credentials SET password_hash=$2,password_changed_at=$3,updated_at=$3,credential_version=credential_version+1,
 failed_login_count=0,locked_until=NULL,setup_digest=NULL,setup_deadline=NULL,setup_expires_at=NULL
 WHERE user_id=$1::uuid AND setup_digest=$4 AND setup_deadline>$3 AND setup_expires_at>$3 AND password_hash=$5 AND (locked_until IS NULL OR locked_until<=$3)`, u.ID, hash, now, u.SetupDigest, u.PasswordHash)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return identity.ErrAccountConflict
	}
	if err = invalidateAccess(ctx, tx, u.ID, now); err != nil {
		return err
	}
	a, err := getAccountTx(ctx, tx, u.ID)
	if err != nil {
		return err
	}
	if err = insertAccountHistory(ctx, tx, a, u.ID, "Operator completed password setup and verified authenticator"); err != nil {
		return err
	}
	return tx.Commit()
}

package identity

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"strings"
	"time"
)

var ErrSetupExpired = errors.New("temporary password expired")
var ErrPasswordPolicy = errors.New("choose a different password of at least 20 characters")

const SetupLifetime = 24 * time.Hour

type SetupChallenge struct {
	Token     string    `json:"token"`
	Secret    string    `json:"secret"`
	ExpiresAt time.Time `json:"expiresAt"`
}
type SetupRepository interface {
	StartSetup(context.Context, User, []byte, string, time.Time, time.Time) error
	CommitSetup(context.Context, User, string, time.Time) error
}

func canSetup(u User, now time.Time) bool {
	return (u.Status == StatusInvited || u.Status == StatusActive) && u.SetupExpiresAt != nil && u.SetupExpiresAt.After(now) && (u.LockedUntil == nil || !u.LockedUntil.After(now))
}

func (s *Service) beginSetup(ctx context.Context, u User, now time.Time) (LoginResult, error) {
	repo, ok := s.users.(SetupRepository)
	if u.SetupExpiresAt != nil && !u.SetupExpiresAt.After(now) {
		return LoginResult{}, ErrSetupExpired
	}
	if !ok || !canSetup(u, now) {
		return LoginResult{}, ErrInvalidCredentials
	}
	secret, err := generateTOTPSecret()
	if err != nil {
		return LoginResult{}, err
	}
	token, digest, err := randomToken()
	if err != nil {
		return LoginResult{}, err
	}
	deadline := now.Add(10 * time.Minute)
	if u.SetupExpiresAt.Before(deadline) {
		deadline = *u.SetupExpiresAt
	}
	if err := repo.StartSetup(ctx, u, digest[:], secret, deadline, now); err != nil {
		return LoginResult{}, err
	}
	return LoginResult{MFARequired: true, Setup: &SetupChallenge{token, secret, deadline}}, nil
}

func (s *Service) CompleteSetup(ctx context.Context, email, token, password, code string, attempt AttemptContext) (LoginResult, error) {
	repo, ok := s.users.(SetupRepository)
	if !ok {
		return LoginResult{}, ErrInvalidCredentials
	}
	u, err := s.users.ByEmail(ctx, email)
	now := s.clock().UTC()
	d := sha256.Sum256([]byte(token))
	if err != nil || !canSetup(u, now) || u.SetupDeadline == nil || !u.SetupDeadline.After(now) || subtle.ConstantTimeCompare(u.SetupDigest, d[:]) != 1 {
		return LoginResult{}, ErrInvalidCredentials
	}
	if len([]rune(strings.TrimSpace(password))) < 20 || len(password) > 1024 || VerifyPassword(u.PasswordHash, password) {
		return LoginResult{}, ErrPasswordPolicy
	}
	if !VerifyTOTP(u.TOTPSecret, strings.TrimSpace(code), now) {
		s.recordFailure(ctx, u)
		s.recordEvent(ctx, EventMFAFailed, u.ID, attempt, nil)
		return LoginResult{}, ErrInvalidMFA
	}
	hash, err := HashPassword(password)
	if err != nil {
		return LoginResult{}, err
	}
	if err = repo.CommitSetup(ctx, u, hash, s.clock().UTC()); err != nil {
		return LoginResult{}, err
	}
	u, err = s.users.ByID(ctx, u.ID)
	if err != nil || u.Status != StatusActive || u.SetupExpiresAt != nil || u.PasswordHash != hash {
		return LoginResult{}, ErrInvalidCredentials
	}
	s.recordEvent(ctx, EventMFASucceeded, u.ID, attempt, nil)
	return s.createSession(ctx, u, true, attempt)
}

type setupState struct {
	expires, deadline time.Time
	digest            []byte
}

func (r *MemoryAdministrationRepository) StartSetup(_ context.Context, u User, d []byte, secret string, deadline, now time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	current, err := r.userLocked(u.ID)
	if err != nil || !canSetup(current, now) || current.PasswordHash != u.PasswordHash {
		return ErrAccountConflict
	}
	r.setup[u.ID] = setupState{*current.SetupExpiresAt, deadline, d}
	r.totp[u.ID] = secret
	return nil
}
func (r *MemoryAdministrationRepository) CommitSetup(_ context.Context, u User, hash string, now time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	current, err := r.userLocked(u.ID)
	if err != nil || !canSetup(current, now) || current.SetupDeadline == nil || !current.SetupDeadline.After(now) || subtle.ConstantTimeCompare(current.SetupDigest, u.SetupDigest) != 1 {
		return ErrAccountConflict
	}
	a := r.accounts[u.ID]
	a.Status = StatusActive
	a.MFARequired = true
	a.UpdatedAt = now
	a.Version++
	r.accounts[u.ID] = a
	r.passwords[u.ID] = hash
	r.loginState[u.ID] = memoryLoginState{}
	delete(r.setup, u.ID)
	return nil
}

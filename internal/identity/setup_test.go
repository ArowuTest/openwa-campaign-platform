package identity

import (
	"context"
	"encoding/base32"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestOperatorSetupLifecycle(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	r := NewMemoryAdministrationRepository("COMPLIANCE_REVIEWER")
	s := NewService(r, time.Hour, 2*time.Hour)
	s.clock = func() time.Time { return now }
	a := NewAdministrationService(r, s.sessions)
	a.clock = s.clock
	temp := "new-temporary-operator-test"
	password := "new-permanent-operator-test"
	email := "operator@example.test"
	provisioned, err := a.Create(ctx, CreateAccountInput{Email: email, DisplayName: "Test Operator", TemporaryPassword: temp, ActorID: "admin", Reason: "Test operator setup", RoleCodes: []string{"COMPLIANCE_REVIEWER"}})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(provisioned)
	if strings.Contains(string(data), "totpSecret") {
		t.Fatal("admin received a secret")
	}
	start := func() *SetupChallenge {
		l, err := s.Login(ctx, email, temp)
		if err != nil || l.SessionToken != "" || l.ChallengeToken != "" || l.Setup == nil {
			t.Fatalf("unexpected sign in %v", err)
		}
		return l.Setup
	}
	otp := func(c *SetupChallenge) string {
		key, e := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(c.Secret)
		if e != nil {
			t.Fatal(e)
		}
		return totpCode(key, now.Unix()/30)
	}
	finish := func(c *SetupChallenge, p, code string) (LoginResult, error) {
		return s.CompleteSetup(ctx, email, c.Token, p, code, AttemptContext{CorrelationID: "test"})
	}
	old := start()
	current := start()
	if old.Secret == current.Secret {
		t.Fatal("reused secret")
	}
	if _, err = finish(old, password, otp(old)); err == nil {
		t.Fatal("superseded setup accepted")
	}
	if _, err = s.VerifyMFA(ctx, current.Token, otp(current)); err == nil {
		t.Fatal("setup accepted as MFA")
	}
	if _, err = finish(current, temp, otp(current)); err != ErrPasswordPolicy {
		t.Fatal("temporary password reused")
	}
	if _, err = finish(current, password, "bad"); err != ErrInvalidMFA {
		t.Fatal("invalid OTP accepted")
	}
	u, _ := r.ByEmail(ctx, email)
	if u.Status != StatusInvited || !VerifyPassword(u.PasswordHash, temp) {
		t.Fatal("premature activation")
	}
	done, err := finish(current, password, otp(current))
	if err != nil || done.SessionToken == "" {
		t.Fatalf("setup failed %v", err)
	}
	if _, err = finish(current, password, otp(current)); err == nil {
		t.Fatal("setup replay")
	}
	if _, err = s.Login(ctx, email, temp); err == nil {
		t.Fatal("old password accepted")
	}
	next, err := s.Login(ctx, email, password)
	if err != nil || next.Setup != nil || next.ChallengeToken == "" {
		t.Fatal("ordinary MFA missing")
	}
	reset, err := a.ResetCredentials(ctx, u.ID, ResetCredentialInput{ExpectedVersion: 2, TemporaryPassword: temp, ActorID: "admin", Reason: "Test recovery"})
	if err != nil || reset.SessionsRevoked != 1 {
		t.Fatalf("reset failed %v", err)
	}
	if _, _, err = s.Authenticate(ctx, done.SessionToken); err == nil {
		t.Fatal("session survived reset")
	}
	if _, err = s.VerifyMFA(ctx, next.ChallengeToken, otp(current)); err == nil {
		t.Fatal("old challenge survived reset")
	}
	current = start()
	now = now.Add(11 * time.Minute)
	if _, err = finish(current, password, otp(current)); err == nil {
		t.Fatal("expired setup accepted")
	}
	current = start()
	if _, err = a.Update(ctx, u.ID, UpdateAccountInput{ExpectedVersion: 3, ActorID: "admin", Reason: "Operator suspended", Status: StatusSuspended, DisplayName: "Test Operator", RoleCodes: []string{"COMPLIANCE_REVIEWER"}, MFARequired: true}); err != nil {
		t.Fatal(err)
	}
	if _, err = finish(current, password, otp(current)); err == nil {
		t.Fatal("suspended setup accepted")
	}
	if _, err = s.Login(ctx, email, temp); err == nil {
		t.Fatal("suspended sign in accepted")
	}
}

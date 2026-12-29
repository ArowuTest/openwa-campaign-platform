package httpserver

import (
	"campaign-platform/internal/identity"
	"campaign-platform/internal/shared/httpx"
	"errors"
	"net/http"
)

func (s *Server) completeSetup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var input struct {
		Email    string `json:"email"`
		Token    string `json:"token"`
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := httpx.DecodeJSON(w, r, 64<<10, &input); err != nil {
		httpx.WriteError(w, r, 400, "INVALID_JSON", "Invalid setup request.", nil)
		return
	}
	result, err := s.deps.Identity.CompleteSetup(r.Context(), input.Email, input.Token, input.Password, input.Code, authenticationAttempt(r, input.Email))
	if errors.Is(err, identity.ErrPasswordPolicy) {
		httpx.WriteError(w, r, 400, "PASSWORD_POLICY", "Use a different password with at least 20 characters.", nil)
		return
	}
	if errors.Is(err, identity.ErrInvalidMFA) {
		httpx.WriteError(w, r, 401, "SETUP_CODE", "Check the current six-digit code in your authenticator.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, 401, "SETUP_FAILED", "Setup is unavailable. Sign in again or ask your administrator for a new temporary password.", nil)
		return
	}
	s.setAuthenticationCookies(w, result.SessionToken, result.CSRFToken, result.ExpiresAt)
	w.WriteHeader(http.StatusNoContent)
}

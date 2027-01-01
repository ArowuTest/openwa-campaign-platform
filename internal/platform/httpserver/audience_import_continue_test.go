package httpserver

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"campaign-platform/internal/audience/importer"
	"campaign-platform/internal/identity"
)

type continuationProbe struct {
	importer.ImportRepository
	calls int
}

func (r *continuationProbe) ContinueUpload(_ context.Context, id, actor string, version int64, _ time.Time) (importer.ImportBatch, error) {
	r.calls++
	if actor != "maker" || id != "batch" || version != 4 {
		return importer.ImportBatch{}, importer.ErrMakerChecker
	}
	return importer.ImportBatch{ID: id, Status: importer.ImportApproved, ApprovedBy: actor}, nil
}

func TestContinueUploadUsesAuthenticatedOperatorAndRecentMFA(t *testing.T) {
	repo := &continuationProbe{}
	ids := identity.NewService(identity.NewMemoryRepository(), 30*time.Minute, 12*time.Hour)
	server := New(slog.New(slog.NewTextHandler(io.Discard, nil)), Dependencies{Identity: ids, AudienceImports: &importer.ImportService{Repository: repo}})
	for _, tc := range []struct {
		actor         string
		age           time.Duration
		status, calls int
	}{
		{"maker", 11 * time.Minute, 403, 0}, {"other", time.Minute, 403, 1}, {"maker", time.Minute, 200, 2},
	} {
		now := time.Now().Add(-tc.age)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/audience-imports/batch/continue", strings.NewReader(`{"expectedVersion":4}`))
		req.SetPathValue("id", "batch")
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(identity.WithPrincipal(req.Context(), identity.Principal{User: identity.User{ID: tc.actor}, Session: identity.Session{MFAVerifiedAt: &now}}))
		res := httptest.NewRecorder()
		server.continueAudienceImport(res, req)
		if res.Code != tc.status || repo.calls != tc.calls {
			t.Fatalf("operator %s HTTP %d calls %d body %s", tc.actor, res.Code, repo.calls, res.Body.String())
		}
	}
}

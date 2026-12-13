package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"campaign-platform/internal/consent"
	"campaign-platform/internal/identity"
)

type unavailableConsentDecisionRepository struct{ *consent.MemoryRepository }

func (r unavailableConsentDecisionRepository) Get(context.Context, string) (consent.Review, error) {
	return consent.Review{}, errors.New("pq: private database diagnostic")
}

func TestConsentDecisionErrorContract(t *testing.T) {
	repo := consent.NewMemoryRepository()
	review := consent.Review{ID: "00000000-0000-4000-8000-000000000010", Status: consent.StatusPending, Version: 2, CreatedBy: "maker", SubmittedBy: "submitter", PrivacyNoticeReviewed: true, OptOutProcessReviewed: true, SampleRecordsReviewed: true}
	if err := repo.Create(context.Background(), review); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, actor, code string
		repository        consent.Repository
		expectedVersion   int
		expiresAt         time.Time
		status            int
	}{
		{"creator cannot decide", "maker", "CONSENT_INDEPENDENT_REVIEWER_REQUIRED", repo, 2, time.Now().Add(time.Hour), 422},
		{"submitter cannot decide", "submitter", "CONSENT_INDEPENDENT_REVIEWER_REQUIRED", repo, 2, time.Now().Add(time.Hour), 422},
		{"stale version", "checker", "CONSENT_VERSION_CONFLICT", repo, 1, time.Now().Add(time.Hour), 409},
		{"invalid expiry", "checker", "CONSENT_DECISION_INVALID", repo, 2, time.Now().Add(-time.Hour), 422},
		{"database unavailable", "checker", "INTERNAL_ERROR", unavailableConsentDecisionRepository{repo}, 2, time.Now().Add(time.Hour), 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload, _ := json.Marshal(map[string]any{"decision": "APPROVED", "expectedVersion": tc.expectedVersion, "expiresAt": tc.expiresAt, "reason": "Synthetic QA decision"})
			req := httptest.NewRequest(http.MethodPost, "/api/v1/consent-reviews/"+review.ID+"/decision", bytes.NewReader(payload))
			req.SetPathValue("id", review.ID)
			req = req.WithContext(identity.WithPrincipal(req.Context(), identity.Principal{User: identity.User{ID: tc.actor}}))
			rec := httptest.NewRecorder()
			server := &Server{deps: Dependencies{ConsentReviews: consent.NewService(tc.repository)}, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
			server.decideConsentReview(rec, req)
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if rec.Code != tc.status || body["error"] != tc.code {
				t.Fatalf("expected %d %s, got %d %s", tc.status, tc.code, rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "private database diagnostic") {
				t.Fatal("private database diagnostic leaked")
			}
			if tc.name == "invalid expiry" && !strings.Contains(rec.Body.String(), "future expiry") {
				t.Fatal("missing actionable expiry message")
			}
			saved, err := repo.Get(context.Background(), review.ID)
			if err != nil || saved.Status != consent.StatusPending || saved.Version != 2 {
				t.Fatalf("rejected decision mutated record: %+v %v", saved, err)
			}
		})
	}
}

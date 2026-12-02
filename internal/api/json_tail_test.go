package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

type reviewDecodeSpy struct {
	learningOps
	calls int
}

func (s *reviewDecodeSpy) ReviewFinding(context.Context, string, operations.ReviewInput) (*model.FindingReview, error) {
	s.calls++
	return &model.FindingReview{}, nil
}

type draftDecodeSpy struct {
	backendsOps
	calls int
}

func (s *draftDecodeSpy) ValidateCampaignLLMConfig(model.CampaignConfig) error {
	s.calls++
	return nil
}

// Legacy JSON routes retain their limits, errors and unknown-field compatibility.
func TestLegacyJSONRejectsTrailingBytesBeforeEffects(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	cfg, err := json.Marshal(baseValidConfig())
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []struct {
		method, path, body, code, message string
		limit, status                     int
	}{
		{"PATCH", "/recordings/" + id + "/kind", `{"kind":"scenario"}`, "INVALID_BODY", "kind must be independent or scenario", 4096, 200},
		{"POST", "/findings/" + id + "/reviews", `{"label":"true_positive","reviewer":"test","expected_revision":0}`, "INVALID_BODY", "a valid review JSON object is required", 8192, 201},
		{"POST", "/campaigns/validate", string(cfg), "INVALID_CONFIG", "invalid campaign configuration", 2 << 20, 200},
	} {
		t.Run(route.path, func(t *testing.T) {
			writes := 0
			s := newTestServer(t, func(c *testServerConfig) {
				c.Recordings = &mockRecordingStore{setKindFn: func(_ context.Context, id string, kind model.RecordingKind) (*model.RecordingSession, error) {
					writes++
					return &model.RecordingSession{ID: id, Kind: kind}, nil
				}}
			})
			reviews := &reviewDecodeSpy{learningOps: s.learningOps}
			drafts := &draftDecodeSpy{backendsOps: s.backendsOps}
			s.learningOps, s.backendsOps = reviews, drafts
			for _, tail := range []string{" {}", " null", " PRIVATE_TRAILING", strings.Repeat(" ", route.limit)} {
				request := httptest.NewRequest(route.method, "/api/v1"+route.path, strings.NewReader(route.body+tail))
				request.ContentLength = -1
				w := httptest.NewRecorder()
				s.router.ServeHTTP(w, request)
				var out errorView
				if json.Unmarshal(w.Body.Bytes(), &out) != nil || w.Code != 400 || out.Error != route.code || out.Message != route.message || out.RequestID == "" {
					t.Fatal(w.Code, w.Body.String())
				}
				if writes+reviews.calls+drafts.calls != 0 {
					t.Fatal("invalid JSON reached application work")
				}
			}
			body := strings.TrimSuffix(route.body, "}") + `,"unknown_field":true}`
			request := httptest.NewRequest(route.method, "/api/v1"+route.path, strings.NewReader(body+strings.Repeat(" ", route.limit-len(body))))
			w := httptest.NewRecorder()
			s.router.ServeHTTP(w, request)
			if w.Code != route.status || writes+reviews.calls+drafts.calls != 1 {
				t.Fatal("valid boundary or unknown fields changed", w.Code, w.Body.String())
			}
		})
	}
}

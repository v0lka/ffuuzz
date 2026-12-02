package api

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// Decode errors precede store access and never admit caller-supplied model blobs.
func TestMLTriageStrictInputs(t *testing.T) {
	s := newTestServer(t)
	id := uuid.NewString()
	for _, action := range []string{"models", "runs"} {
		for _, body := range []string{"null", "[]", "{} {}", `{"model_json":"injected"}`, `{"cluster":{"epsilon":NaN}}`, strings.Repeat(" ", 17<<10) + "{}"} {
			r := httptest.NewRequest("POST", "/api/v1/campaigns/"+id+"/ml-triage/"+action, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			s.router.ServeHTTP(w, r)
			if w.Code != 400 && w.Code != 413 {
				t.Fatalf("%s %q status=%d %s", action, body[:min(len(body), 80)], w.Code, w.Body.String())
			}
		}
		r := httptest.NewRequest("POST", "/api/v1/campaigns/"+id+"/ml-triage/"+action, strings.NewReader("{}"))
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		if w.Code != 415 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}

// Priority is a separate human label and may be absent or cleared on revision.
func TestLearningReviewPriorityValidation(t *testing.T) {
	s, f, store, _ := preparationServer(t)
	path := "findings/" + f.ID + "/reviews"
	for _, body := range []map[string]any{
		{"label": "true_positive", "priority": -1, "reviewer": "analyst", "expected_revision": 0},
		{"label": "false_positive", "priority": 4, "reviewer": "analyst", "expected_revision": 0},
		{"label": "unknown", "priority": 0, "reviewer": "analyst", "expected_revision": 0},
	} {
		w := triageAPIRequest(t, s, "POST", path, body)
		if w.Code != 422 || !strings.Contains(w.Body.String(), "INVALID_PRIORITY") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	w := triageAPIRequest(t, s, "POST", path, map[string]any{"label": "true_positive", "priority": 0, "reviewer": "analyst", "expected_revision": 0})
	if w.Code != 201 || len(store.reviews) != 1 || store.reviews[0].Priority == nil || *store.reviews[0].Priority != 0 {
		t.Fatal(w.Code, w.Body.String())
	}
	w = triageAPIRequest(t, s, "GET", "campaigns/"+f.CampaignID+"/dataset", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"priority":0`) {
		t.Fatal(w.Code, w.Body.String())
	}
	w = triageAPIRequest(t, s, "POST", path, map[string]any{"label": "false_positive", "reviewer": "analyst", "expected_revision": 1})
	if w.Code != 201 || len(store.reviews) != 2 || store.reviews[1].Priority != nil {
		t.Fatal(w.Code, w.Body.String())
	}
}

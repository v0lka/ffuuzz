package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
)

// The route is tested with the real shared report operation, not a rendered stub.
type apiReportStore struct {
	snapshot *model.CampaignReportSnapshot
	err      error
	calls    atomic.Int32
}

func (s *apiReportStore) CampaignReportSnapshot(context.Context, string) (*model.CampaignReportSnapshot, error) {
	s.calls.Add(1)
	return s.snapshot, s.err
}

func TestCampaignReportAPIDownloadAndStrictOptions(t *testing.T) {
	id := uuid.NewString()
	store := &apiReportStore{snapshot: &model.CampaignReportSnapshot{AsOf: time.Now().UTC(), Campaign: model.CampaignReportInfo{ID: id, Status: model.CampaignFinished}}}
	for range 120 {
		store.snapshot.Findings = append(store.snapshot.Findings, model.CampaignReportFinding{ID: uuid.NewString(), Type: "SERVER_ERROR", Status: "CONFIRMED", Endpoint: "/items?token=PRIVATE_QUERY", EvidenceState: "MISSING"})
	}
	service := operations.NewEphemeral(operations.Config{Reports: store})
	defer func() { _ = service.Close(context.Background()) }()
	s := newTestServer(t, func(cfg *testServerConfig) { cfg.Operations = service })
	path := "/api/v1/campaigns/" + id + "/report"
	for _, tc := range []struct {
		method, suffix, body string
		status               int
	}{
		{"GET", "?format=json", "", 200},
		{"POST", "", `{"format":"html","sections":["summary","findings"]}`, 200},
		{"GET", "?format=json&sections=evidence", "", 200},
		{"POST", "", `{"format":"pdf","preset":"executive"}`, 200},
		{"GET", "?format=pdf&sections=findings", "", 200},
		{"POST", "", `{"format":"rtf"}`, 400},
		{"POST", "", `{"template":"{{exec}}"}`, 400},
		{"POST", "", `{} {}`, 400},
		{"POST", "", `null`, 400},
		{"POST", "", `[]`, 400},
		{"POST", "", `{"preset":"` + strings.Repeat("a", 9000) + `"}`, 413},
		{"GET", "?format=json&format=html", "", 400},
		{"GET", "?sections=summary,summary", "", 400},
		{"GET", "?sections=", "", 400},
		{"GET", "?format=json&unknown=1", "", 400},
		{"GET", "?preset=" + strings.Repeat("a", 9000), "", 413},
	} {
		before := store.calls.Load()
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, httptest.NewRequest(tc.method, path+tc.suffix, strings.NewReader(tc.body)))
		if w.Code != tc.status || strings.Contains(w.Body.String(), "PRIVATE_QUERY") {
			t.Fatalf("%s %s: %d %s", tc.method, tc.suffix, w.Code, w.Body.String())
		}
		if tc.status != 200 {
			if store.calls.Load() != before {
				t.Fatal("invalid report accessed storage")
			}
			continue
		}
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(w.Header().Get("Content-Disposition"), `attachment; filename="ffuuzz-`+id) {
			t.Fatal("missing private download headers")
		}
		if tc.suffix == "?format=json" {
			var d findingreport.CampaignDocument
			if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || d.Findings == nil || len(*d.Findings) != 120 || d.Summary.Total != 120 {
				t.Fatalf("partial JSON report: %v", err)
			}
		}
		if strings.Contains(tc.suffix, "format=pdf") || strings.Contains(tc.body, `"format":"pdf"`) {
			if w.Header().Get("Content-Type") != "application/pdf" || !strings.HasSuffix(w.Header().Get("Content-Disposition"), `.pdf"`) || !bytes.HasPrefix(w.Body.Bytes(), []byte("%PDF-")) || !bytes.HasSuffix(bytes.TrimSpace(w.Body.Bytes()), []byte("%%EOF")) {
				t.Fatal("PDF download was corrupted or sent as a base64 envelope")
			}
		}
	}
	store.err = errors.New("postgres PRIVATE_DB_PATH")
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	if w.Code != 500 || strings.Contains(w.Body.String(), "PRIVATE_DB_PATH") {
		t.Fatal("internal storage error exposed")
	}
}

func TestCampaignReportAPIAccessPolicyRunsBeforeRead(t *testing.T) {
	id := uuid.NewString()
	store := &apiReportStore{}
	service := operations.NewEphemeral(operations.Config{Reports: store})
	defer func() { _ = service.Close(context.Background()) }()
	key := strings.Repeat("report-key-", 4)
	s := newTestServer(t, func(cfg *testServerConfig) { cfg.Operations = service; cfg.Addr = "127.0.0.1:8081"; cfg.APIToken = key })
	for _, tc := range []struct {
		token, origin string
		status        int
	}{
		{"", "", 401}, {key, "https://attacker.example", 403}, {key, "http://localhost:8081", 404},
	} {
		req := httptest.NewRequest("GET", "http://localhost:8081/api/v1/campaigns/"+id+"/report", nil)
		req.RemoteAddr = "127.0.0.1:1234"
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		s.httpServer.Handler.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Fatalf("access status=%d body=%s", w.Code, w.Body)
		}
	}
	if store.calls.Load() != 1 {
		t.Fatal("unauthorized report reached storage")
	}
}

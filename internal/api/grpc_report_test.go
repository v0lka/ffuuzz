package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
)

type apiNativeReportStore struct {
	snapshot model.GRPCCampaignReportSnapshot
}

func (s apiNativeReportStore) GRPCCampaignReportSnapshot(context.Context, string) (*model.GRPCCampaignReportSnapshot, error) {
	v := s.snapshot
	return &v, nil
}

// Native downloads inherit the HTTP report parser and response protections.
func TestNativeCampaignReportAPIRoutesFormatsAndProtocolIsolation(t *testing.T) {
	id := uuid.NewString()
	store := apiNativeReportStore{snapshot: model.GRPCCampaignReportSnapshot{AsOf: time.Now().UTC(), Campaign: model.GRPCCampaign{ID: id, SchemaID: uuid.NewString(), Method: "/example.S/Call", Status: "INTERRUPTED", ErrorCode: "PRIVATE_DB_ERROR"}}}
	service := operations.NewEphemeral(operations.Config{GRPCReports: store})
	defer func() { _ = service.Close(context.Background()) }()
	s := newTestServer(t, func(cfg *testServerConfig) { cfg.Operations = service })
	path := "/api/v1/grpc/campaigns/" + id + "/report"
	for _, tc := range []struct {
		method, suffix, body string
		status               int
	}{
		{"GET", "?format=json", "", 200},
		{"GET", "?format=pdf", "", 200},
		{"POST", "", `{"format":"csv","preset":"technical"}`, 200},
		{"POST", "", `{"format":"markdown","sections":["summary"]}`, 200},
		{"POST", "", `{"format":"html"}`, 200},
		{"GET", "?format=json&format=csv", "", 400},
		{"GET", "?protocol=http", "", 400},
		{"POST", "", `{"format":"json","protocol":"http"}`, 400},
		{"POST", "", `null`, 400},
	} {
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, httptest.NewRequest(tc.method, path+tc.suffix, strings.NewReader(tc.body)))
		if w.Code != tc.status || strings.Contains(w.Body.String(), "PRIVATE_") {
			t.Fatalf("native %s %s: %d", tc.method, tc.suffix, w.Code)
		}
		if tc.status != 200 {
			continue
		}
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") || !strings.Contains(w.Header().Get("Content-Disposition"), id) {
			t.Fatal("native report missing private download headers")
		}
		if tc.suffix == "?format=json" {
			var d findingreport.GRPCCampaignDocument
			if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || d.Protocol != "grpc" || d.Campaign.Status != "INTERRUPTED" || !d.Interim || d.Findings == nil || len(*d.Findings) != 0 {
				t.Fatal("invalid native download", err)
			}
		}
		if tc.suffix == "?format=pdf" && (!bytes.HasPrefix(w.Body.Bytes(), []byte("%PDF-")) || w.Header().Get("Content-Type") != "application/pdf") {
			t.Fatal("native PDF was not decoded")
		}
	}
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/campaigns/"+id+"/report?format=json", nil))
	if w.Code != 503 {
		t.Fatal("HTTP report guessed a native campaign", w.Code)
	}
}

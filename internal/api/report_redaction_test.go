package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
)

// Actual GET/POST downloads use the shared policy; explicit raw access survives.
func TestReportRedactionAcrossRESTDownloads(t *testing.T) {
	const private = "PRIVATE_REST_TRAFFIC_CANARY"
	const pointer = "PRIVATE_REST_POINTER_CANARY"
	campaignID, findingID, artifactID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	details := &model.FindingDetails{HTTPStatus: 200, HeaderName: "X-Debug-Token", ObservedHeaderValue: private, ReflectionContext: private}
	payload := model.ArtifactPayload{
		FindingID: findingID, CampaignID: campaignID,
		FailureCriterion:    model.FailureCriterion{FormalDetails: details},
		FormalAnomalyConfig: &model.AnomalyConfig{DetectDiff: true, DiffIgnoreJSONPaths: []string{"/accounts/" + pointer}},
		Session:             model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/target"}}}},
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := artifactio.Write(context.Background(), dir, "report/proof.json", data); err != nil {
		t.Fatal(err)
	}
	receipt := model.Artifact{ID: artifactID, FindingID: findingID, FilePath: "report/proof.json", State: "READY", SHA256: artifactio.Digest(data), SizeBytes: int64(len(data))}
	store := &apiReportStore{snapshot: &model.CampaignReportSnapshot{AsOf: time.Now().UTC(), Campaign: model.CampaignReportInfo{ID: campaignID, Status: model.CampaignFinished}, Findings: []model.CampaignReportFinding{{ID: findingID, Type: "HEADER_CHANGE", Status: "CONFIRMED", Severity: "INFO", ArtifactID: artifactID, EvidenceState: "READY"}}}}
	service := operations.NewEphemeral(operations.Config{Reports: store, ArtifactDir: dir, Artifacts: &mockArtifactStore{getByFindingIDFn: func(context.Context, string) (*model.Artifact, error) { copy := receipt; return &copy, nil }}})
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	s := newTestServer(t, func(cfg *testServerConfig) { cfg.Operations = service })
	// Acceptance can extract PDF text independently without a runtime dependency.
	savePDF := func(name string, data []byte) {
		t.Helper()
		if output := os.Getenv("FFUUZZ_REDACTION_TEST_OUTPUT_DIR"); output != "" {
			if !filepath.IsAbs(output) {
				t.Fatal("absolute PDF acceptance directory required")
			}
			if err := os.WriteFile(filepath.Join(output, name+".pdf"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, method := range []string{"GET", "POST"} {
		for _, format := range []string{"json", "csv", "html", "markdown", "pdf"} {
			t.Run(method+"_"+format, func(t *testing.T) {
				path := "/api/v1/campaigns/" + campaignID + "/report"
				body := ""
				if method == "GET" {
					path += "?format=" + format + "&artifact_mode=redacted"
				} else {
					body = fmt.Sprintf(`{"format":%q,"artifact_mode":"redacted"}`, format)
				}
				w := httptest.NewRecorder()
				s.router.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
				if w.Code != 200 || bytes.Contains(w.Body.Bytes(), []byte(private)) || bytes.Contains(w.Body.Bytes(), []byte(pointer)) || w.Header().Get("Cache-Control") != "no-store" {
					t.Fatal("private traffic escaped a redacted REST report", w.Code)
				}
				if format == "pdf" {
					if !bytes.HasPrefix(w.Body.Bytes(), []byte("%PDF-")) {
						t.Fatal("invalid PDF download")
					}
					savePDF("redacted-"+method, w.Body.Bytes())
				}
			})
		}
	}
	// The local private download must retain exactly the published replay bytes.
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/findings/"+findingID+"/artifact", nil))
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), data) {
		t.Fatal("private artifact download was altered")
	}
	for _, format := range []string{"json", "html"} {
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/campaigns/"+campaignID+"/report?format="+format+"&artifact_mode=raw", nil))
		if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte(private)) || !bytes.Contains(w.Body.Bytes(), []byte(pointer)) {
			t.Fatal("explicit raw report lost local replay data", format)
		}
	}
	// A raw positive control proves the PDF parser can recover the canary text.
	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/campaigns/"+campaignID+"/report?format=pdf&artifact_mode=raw", nil))
	if w.Code != 200 || !bytes.HasPrefix(w.Body.Bytes(), []byte("%PDF-")) {
		t.Fatal("invalid raw PDF control", w.Code)
	}
	savePDF("raw-control", w.Body.Bytes())
}

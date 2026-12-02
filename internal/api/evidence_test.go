package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

type preparedEvidenceAnalyzer struct {
	calls int
	last  *model.FindingEvidence
}

func (a *preparedEvidenceAnalyzer) AnalyzeEvidence(_ context.Context, e *model.FindingEvidence) (*model.LLMAnalysis, error) {
	a.calls++
	a.last = e
	return &model.LLMAnalysis{Classification: "stub", Severity: model.SeverityLow}, nil
}

type evidenceFindingStore struct {
	*mockFindingStore
	writes int
}

func (s *evidenceFindingStore) UpdateLLMAnalysis(context.Context, string, []byte) error {
	s.writes++
	return nil
}

func TestPreparedEvidenceReadAndAnalyzeUseVerifiedArtifact(t *testing.T) {
	index := 12
	f := model.Finding{ID: uuid.NewString(), CampaignID: uuid.NewString(), ArtifactID: uuid.NewString(), Type: model.FindingServerError, Status: model.FindingConfirmed, Severity: model.SeverityHigh, MutationPayload: "PRIVATE_MUTATION", Details: model.FindingDetails{ServerErrorEvidence: &model.ServerErrorEvidence{Samples: []model.ServerErrorSample{{Run: 1, Role: "control_before", Outcome: "response", HTTPStatus: 201}}}}}
	p := model.ArtifactPayload{FindingID: f.ID, CampaignID: f.CampaignID, MatchedExchangeIndex: &index, Session: model.RecordingSession{Entries: make([]model.Exchange, 20)}}
	p.Session.Entries[index] = model.Exchange{Request: model.RequestData{Method: "POST", Headers: map[string][]string{"Authorization": {"PRIVATE_AUTH"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"name":"PRIVATE_BODY"}`))}, Response: model.ResponseData{Status: 500, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"error":"SQL syntax PRIVATE_RESPONSE"}`))}}
	dir := t.TempDir()
	data, _ := json.Marshal(p)
	if err := os.WriteFile(filepath.Join(dir, "a.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(data)
	a := model.Artifact{ID: f.ArtifactID, FindingID: f.ID, State: "READY", FilePath: "a.json", SizeBytes: int64(len(data)), SHA256: hex.EncodeToString(hash[:])}
	store := &evidenceFindingStore{mockFindingStore: &mockFindingStore{getByIDFn: func(context.Context, string) (*model.Finding, error) { return &f, nil }}}
	analyzer := &preparedEvidenceAnalyzer{}
	ops := operations.NewEphemeral(operations.Config{Findings: store, Artifacts: &mockArtifactStore{getByFindingIDFn: func(context.Context, string) (*model.Artifact, error) { return &a, nil }}, ArtifactDir: dir, Analyzer: analyzer})
	t.Cleanup(func() { _ = ops.Close(context.Background()) })
	srv := newTestServer(t, func(c *testServerConfig) { c.Operations = ops })
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	read := httptest.NewRecorder()
	srv.router.ServeHTTP(read, httptest.NewRequest("GET", "/api/v1/findings/"+f.ID+"/evidence", nil))
	var got model.FindingEvidence
	if read.Code != 200 || json.Unmarshal(read.Body.Bytes(), &got) != nil || got.State != "ready" || got.CandidateRequest.ExchangeIndex != index || got.ArtifactID != a.ID || got.Samples[0].Status != 201 {
		t.Fatal("evidence read lost the actual occurrence or live samples", read.Code, read.Body.String())
	}
	if analyzer.calls != 0 || store.writes != 0 || strings.Contains(read.Body.String(), "PRIVATE_") || !strings.Contains(read.Body.String(), "sql syntax") {
		t.Fatal("preparation invoked analysis, persisted data or lost redaction", read.Body.String())
	}
	preview, err := ops.Artifact(context.Background(), f.ID)
	if err != nil || !preview.BodiesOmitted || len(preview.Payload.Session.Entries) > 8 || preview.Payload.Session.Entries[*preview.Payload.MatchedExchangeIndex].Response.BodyB64 != "" {
		t.Fatal("ordinary artifact preview changed", err)
	}
	before, _ := json.Marshal(f)
	analyze := httptest.NewRecorder()
	srv.router.ServeHTTP(analyze, httptest.NewRequest("POST", "/api/v1/findings/"+f.ID+"/analyze", nil))
	after, _ := json.Marshal(f)
	if analyze.Code != 200 || analyzer.calls != 1 || store.writes != 1 || analyzer.last.CandidateRequest.ExchangeIndex != index || string(before) != string(after) {
		t.Fatal("analysis bypassed preparation or changed formal evidence", analyze.Code, analyze.Body.String())
	}
}

func TestEvidenceUnavailableNeverInvokesAnalyzer(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*model.ArtifactPayload, *model.Artifact)
		status int
		code   string
	}{
		{"metadata only", func(p *model.ArtifactPayload, _ *model.Artifact) { p.Session.Entries[0].Response.Status = 0 }, 422, "INSUFFICIENT_EVIDENCE"},
		{"wrong occurrence", func(p *model.ArtifactPayload, _ *model.Artifact) { index := 3; p.MatchedExchangeIndex = &index }, 422, "INSUFFICIENT_EVIDENCE"},
		{"payload identity", func(p *model.ArtifactPayload, _ *model.Artifact) { p.FindingID = uuid.NewString() }, 422, "INSUFFICIENT_EVIDENCE"},
		{"row identity", func(_ *model.ArtifactPayload, a *model.Artifact) { a.FindingID = uuid.NewString() }, 422, "INVALID_ARTIFACT"},
		{"publication incomplete", func(_ *model.ArtifactPayload, a *model.Artifact) { a.State = "PENDING" }, 422, "ARTIFACT_UNAVAILABLE"},
		{"digest mismatch", func(_ *model.ArtifactPayload, a *model.Artifact) { a.SHA256 = strings.Repeat("0", 64) }, 422, "ARTIFACT_UNAVAILABLE"},
		{"unsafe path", func(_ *model.ArtifactPayload, a *model.Artifact) { a.FilePath = "../a.json" }, 400, "INVALID_PATH"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := model.Finding{ID: uuid.NewString(), Details: model.FindingDetails{HTTPStatus: 500}}
			p := model.ArtifactPayload{FindingID: f.ID, Session: model.RecordingSession{Entries: []model.Exchange{{Response: model.ResponseData{Status: 500}}}}}
			a := model.Artifact{FindingID: f.ID, FilePath: "a.json", State: "READY"}
			tc.change(&p, &a)
			dir := t.TempDir()
			data, _ := json.Marshal(p)
			if err := os.WriteFile(filepath.Join(dir, "a.json"), data, 0600); err != nil {
				t.Fatal(err)
			}
			store := &evidenceFindingStore{mockFindingStore: &mockFindingStore{getByIDFn: func(context.Context, string) (*model.Finding, error) { return &f, nil }}}
			analyzer := &preparedEvidenceAnalyzer{}
			ops := operations.NewEphemeral(operations.Config{Findings: store, Artifacts: &mockArtifactStore{getByFindingIDFn: func(context.Context, string) (*model.Artifact, error) { return &a, nil }}, ArtifactDir: dir, Analyzer: analyzer})
			t.Cleanup(func() { _ = ops.Close(context.Background()) })
			srv := newTestServer(t, func(c *testServerConfig) { c.Operations = ops })
			t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
			w := httptest.NewRecorder()
			srv.router.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/findings/"+f.ID+"/analyze", nil))
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) || analyzer.calls != 0 || store.writes != 0 {
				t.Fatal("bad evidence reached analyzer/storage", w.Code, w.Body.String(), analyzer.calls, store.writes)
			}
		})
	}
}

func TestEvidencePreparationWorksWithAnalysisDisabled(t *testing.T) {
	f := model.Finding{ID: uuid.NewString()}
	srv := newTestServer(t, func(c *testServerConfig) {
		c.Findings = &mockFindingStore{getByIDFn: func(context.Context, string) (*model.Finding, error) { return &f, nil }}
	})
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	w := httptest.NewRecorder()
	srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/findings/"+f.ID+"/evidence", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"insufficient_evidence"`) || !strings.Contains(w.Body.String(), "artifact_missing") {
		t.Fatal("preparation requires a configured analyzer", w.Code, w.Body.String())
	}
}

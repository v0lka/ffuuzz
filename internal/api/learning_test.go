package api

import (
	"context"
	"encoding/json"
	"errors"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type preparationStore struct {
	reviews  []model.FindingReview
	runs     []model.AnalysisRun
	beginErr error
}

func (m *preparationStore) AddReview(_ context.Context, _ string, r model.FindingReview, expected int) error {
	if expected != len(m.reviews) {
		return model.ErrReviewConflict
	}
	m.reviews = append(m.reviews, r)
	return nil
}
func (m *preparationStore) ListReviews(_ context.Context, _ string, _, _ int) ([]model.FindingReview, error) {
	out := []model.FindingReview{}
	for i := len(m.reviews) - 1; i >= 0; i-- {
		out = append(out, m.reviews[i])
	}
	return out, nil
}
func (m *preparationStore) ListReviewed(_ context.Context, _ string, _, _ int) ([]model.FindingReview, error) {
	if len(m.reviews) == 0 {
		return nil, nil
	}
	r := m.reviews[len(m.reviews)-1]
	if r.Label == "unknown" {
		return nil, nil
	}
	return []model.FindingReview{r}, nil
}
func (m *preparationStore) BeginAnalysis(_ context.Context, _ string, r model.AnalysisRun) error {
	if m.beginErr != nil {
		return m.beginErr
	}
	m.runs = append(m.runs, r)
	return nil
}
func (m *preparationStore) FinishAnalysis(ctx context.Context, r model.AnalysisRun) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	for i := range m.runs {
		if m.runs[i].ID == r.ID {
			input := m.runs[i].Input
			m.runs[i] = r
			m.runs[i].Input = input
		}
	}
	return nil
}
func (m *preparationStore) ListAnalyses(_ context.Context, _ string, _, _ int) ([]model.AnalysisRun, error) {
	out := []model.AnalysisRun{}
	for i := len(m.runs) - 1; i >= 0; i-- {
		r := m.runs[i]
		r.Input = nil
		out = append(out, r)
	}
	return out, nil
}

func (m *preparationStore) GetAnalysis(_ context.Context, findingID, id string) (*model.AnalysisRun, error) {
	for _, r := range m.runs {
		if r.FindingID == findingID && r.ID == id {
			return &r, nil
		}
	}
	return nil, nil
}

type historicalAnalyzer struct {
	// Provider substitutes are local test fixtures, never real models.
	calls int
	model string
	err   error
}

func (a *historicalAnalyzer) AnalysisIdentity() (string, string) { return a.model, "fixture-prompt-v1" }
func (a *historicalAnalyzer) AnalyzeEvidence(context.Context, *model.FindingEvidence) (*model.LLMAnalysis, error) {
	a.calls++
	if a.err != nil {
		return nil, a.err
	}
	return &model.LLMAnalysis{Classification: "fixture", ModelUsed: a.model, Severity: model.SeverityLow}, nil
}

func preparationServer(t *testing.T) (*Server, *model.Finding, *preparationStore, *historicalAnalyzer) {
	t.Helper()
	f := &model.Finding{ID: uuid.NewString(), CampaignID: uuid.NewString(), Endpoint: "https://private.invalid/users/123?token=PRIVATE_QUERY", Method: "POST", Status: model.FindingConfirmed, Type: model.FindingServerError}
	p := model.ArtifactPayload{FindingID: f.ID, CampaignID: f.CampaignID, Session: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "POST"}, Response: model.ResponseData{Status: 500}, DurationMs: 12}}}}
	root := t.TempDir()
	data, _ := json.Marshal(p)
	if err := os.WriteFile(filepath.Join(root, "a.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	findings := &mockFindingStore{getByIDFn: func(context.Context, string) (*model.Finding, error) { return f, nil }}
	campaigns := &mockCampaignStore{getByIDFn: func(context.Context, string) (*model.Campaign, error) { return &model.Campaign{ID: f.CampaignID}, nil }}
	m := &preparationStore{}
	a := &historicalAnalyzer{model: "ollama/fixture-v1"}
	ops := operations.NewEphemeral(operations.Config{Findings: findings, Campaigns: campaigns, Artifacts: &mockArtifactStore{getByFindingIDFn: func(context.Context, string) (*model.Artifact, error) {
		return &model.Artifact{FindingID: f.ID, FilePath: "a.json"}, nil
	}}, ArtifactDir: root, Learning: m, AnalysisHistory: m, Analyzer: a})
	s := newTestServer(t, func(c *testServerConfig) { c.Operations = ops; c.Findings = findings })
	t.Cleanup(func() { _ = s.Shutdown(context.Background()); _ = ops.Close(context.Background()) })
	return s, f, m, a
}

func preparationRequest(s *Server, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body)))
	return w
}

func TestLearningReviewSnapshotAndExplicitUnknown(t *testing.T) {
	s, f, m, a := preparationServer(t)
	path := "findings/" + f.ID
	for _, suffix := range []string{"reviews", "analyses"} {
		if w := preparationRequest(s, "GET", path+"/"+suffix, ""); w.Code != 204 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	w := preparationRequest(s, "GET", path+"/features", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "candidate_latency_ms") {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, body := range []string{`{"label":"true_positive","reviewer":"analyst"}`, `{"label":"CONFIRMED","reviewer":"analyst","expected_revision":0}`, `{"label":"true_positive","reviewer":"","expected_revision":0}`} {
		w = preparationRequest(s, "POST", path+"/reviews", body)
		if w.Code != 422 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	w = preparationRequest(s, "POST", path+"/reviews", `{"label":"false_positive","reviewer":"analyst","reason":"PRIVATE_NOTE","expected_revision":0}`)
	if w.Code != 201 || len(m.reviews) != 1 || f.Status != model.FindingConfirmed || a.calls != 0 {
		t.Fatal("review altered formal verdict or invoked model", w.Code, w.Body.String())
	}
	snapshot := m.reviews[0].InputSHA256
	w = preparationRequest(s, "POST", path+"/reviews", `{"label":"true_positive","reviewer":"other","expected_revision":0}`)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "REVIEW_CONFLICT") {
		t.Fatal(w.Code, w.Body.String())
	}
	w = preparationRequest(s, "GET", "campaigns/"+f.CampaignID+"/dataset", "")
	var examples []model.DatasetExample
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &examples) != nil || len(examples) != 1 || examples[0].InputSHA256 != snapshot || examples[0].Label != "false_positive" {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, private := range []string{"PRIVATE_", "private.invalid", "/users/", "analyst", "CONFIRMED"} {
		if strings.Contains(w.Body.String(), private) {
			t.Fatal("dataset leaked label source or private values", w.Body.String())
		}
	}
	w = preparationRequest(s, "POST", path+"/reviews", `{"label":"unknown","reviewer":"analyst","expected_revision":1}`)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = preparationRequest(s, "GET", "campaigns/"+f.CampaignID+"/dataset", ""); w.Code != 204 {
		t.Fatal("unknown label remained in training data", w.Code, w.Body.String())
	}
}

func TestAnalysisHistoryReplacementFailureAndWriteBeforeCall(t *testing.T) {
	s, f, m, a := preparationServer(t)
	path := "findings/" + f.ID
	for _, name := range []string{"ollama/fixture-v1", "ollama/fixture-v2"} {
		a.model = name
		w := preparationRequest(s, "POST", path+"/analyze", "")
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	a.err = errors.New("PRIVATE_PROVIDER_ERROR")
	w := preparationRequest(s, "POST", path+"/analyze", "")
	if w.Code != 500 {
		t.Fatal(w.Code, w.Body.String())
	}
	if len(m.runs) != 3 || m.runs[0].ModelUsed != "ollama/fixture-v1" || m.runs[1].ModelUsed != "ollama/fixture-v2" || m.runs[2].Status != "failed" || m.runs[0].InputSHA256 != m.runs[1].InputSHA256 {
		t.Fatalf("history overwritten: %+v", m.runs)
	}
	if len(m.runs[0].Input) == 0 || m.runs[0].EvidenceSchemaVersion != 3 || m.runs[0].PromptVersion != "fixture-prompt-v1" {
		t.Fatal("input provenance missing")
	}
	w = preparationRequest(s, "GET", path+"/analyses", "")
	if w.Code != 200 || strings.Contains(w.Body.String(), `"input":`) || strings.Contains(w.Body.String(), "PRIVATE_PROVIDER_ERROR") {
		t.Fatal(w.Code, w.Body.String())
	}
	w = preparationRequest(s, "GET", path+"/analyses/"+m.runs[0].ID, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"input":`) {
		t.Fatal("exact safe input unavailable", w.Code, w.Body.String())
	}
	w = preparationRequest(s, "GET", path+"/analyses/"+uuid.NewString(), "")
	if w.Code != 404 {
		t.Fatal("unrelated run accessible", w.Code, w.Body.String())
	}
	m.beginErr = model.ErrStorageLimit
	a.err = nil
	before := a.calls
	w = preparationRequest(s, "POST", path+"/analyze", "")
	if w.Code != 507 || a.calls != before {
		t.Fatal("model effect ran without history reservation", w.Code, w.Body.String())
	}
}

func TestDatasetSplitGroupsRepeatedEndpointAcrossMethods(t *testing.T) {
	s, f, m, _ := preparationServer(t)
	path := "findings/" + f.ID
	first := preparationRequest(s, "POST", path+"/reviews", `{"label":"true_positive","reviewer":"analyst","expected_revision":0}`)
	if first.Code != 201 {
		t.Fatal(first.Code, first.Body.String())
	}
	page := preparationRequest(s, "GET", "campaigns/"+f.CampaignID+"/dataset", "")
	var before []model.DatasetExample
	if json.Unmarshal(page.Body.Bytes(), &before) != nil || len(before) != 1 {
		t.Fatal(page.Body.String())
	}
	f.Endpoint = "/users/456?different=PRIVATE"
	f.Method = "DELETE"
	second := preparationRequest(s, "POST", path+"/reviews", `{"label":"false_positive","reviewer":"analyst","expected_revision":1}`)
	if second.Code != 201 {
		t.Fatal(second.Code, second.Body.String())
	}
	page = preparationRequest(s, "GET", "campaigns/"+f.CampaignID+"/dataset", "")
	var after []model.DatasetExample
	if json.Unmarshal(page.Body.Bytes(), &after) != nil || len(after) != 1 {
		t.Fatal(page.Body.String())
	}
	if before[0].Split != after[0].Split || before[0].GroupSHA256 != after[0].GroupSHA256 || m.reviews[0].Label != "true_positive" {
		t.Fatal("related endpoint crossed splits or historical label changed", before, after)
	}
}

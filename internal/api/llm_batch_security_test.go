package api

import (
	"context"
	"encoding/json"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"net/http/httptest"
	"os"
	"path/filepath"

	"testing"
	"time"
)

type batchEvidenceAnalyzer struct {
	evidence chan string
	release  chan struct{}
}

func (a *batchEvidenceAnalyzer) AnalyzeEvidence(ctx context.Context, p *model.FindingEvidence) (*model.LLMAnalysis, error) {
	data, _ := json.Marshal(p)
	a.evidence <- string(data)
	select {
	case <-a.release:
		return &model.LLMAnalysis{Classification: "test"}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestBatchAnalysisWithoutDurableStoreFailsBeforeModelCall(t *testing.T) {
	id, campaign := uuid.NewString(), uuid.NewString()
	finding := model.Finding{ID: id, CampaignID: campaign, MutationPayload: "PRIVATE_MUTATION"}
	findings := &mockFindingStore{
		listAllFn: func(_ context.Context, _ string, findingType string, status string, _ *time.Time, _ int, _ int) ([]model.Finding, error) {
			if findingType != "" || status != string(model.FindingUnconfirmed) {
				t.Errorf("batch filters: type=%q status=%q; want any type and UNCONFIRMED status", findingType, status)
			}
			return []model.Finding{finding}, nil
		},
		getByIDFn: func(_ context.Context, got string) (*model.Finding, error) {
			if got != id {
				t.Errorf("wrong finding ID %q", got)
			}
			return &finding, nil
		},
	}
	root := t.TempDir()
	payload := model.ArtifactPayload{Session: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Headers: map[string][]string{"Authorization": {"PRIVATE_AUTH"}}, BodyB64: "PRIVATE_BODY", Query: "token=PRIVATE_QUERY"}, Response: model.ResponseData{Status: 500}}}}}
	data, _ := json.Marshal(payload)
	if err := os.WriteFile(filepath.Join(root, "artifact.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	artifacts := &mockArtifactStore{getByFindingIDFn: func(_ context.Context, got string) (*model.Artifact, error) {
		if got != id {
			t.Errorf("wrong artifact lookup ID %q", got)
		}
		return &model.Artifact{FilePath: "artifact.json"}, nil
	}}
	analyzer := &batchEvidenceAnalyzer{evidence: make(chan string, 1), release: make(chan struct{})}
	defer close(analyzer.release)
	ops := operations.NewEphemeral(operations.Config{Findings: findings, Artifacts: artifacts, ArtifactDir: root, Analyzer: analyzer})
	defer func() { _ = ops.Close(context.Background()) }()
	srv := newTestServer(t, func(c *testServerConfig) {
		c.Findings = findings
		c.Artifacts = artifacts
		c.Operations = ops
	})
	defer func() { _ = srv.Shutdown(context.Background()) }()
	request := func() int {
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/campaigns/"+campaign+"/analyze", nil))
		return w.Code
	}
	if code := request(); code != 503 {
		t.Fatal("missing durable storage was accepted", code)
	}
	select {
	case <-analyzer.evidence:
		t.Fatal("model invoked without durable state")
	default:
	}
}

package api

import (
	"context"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"net/http/httptest"
	"strings"
	"testing"
)

// Routing fixtures return empty terminal jobs without starting model work.
type batchRouteStore struct {
	operations.BatchStore
	job model.AnalysisJob
}

func (s *batchRouteStore) CreateBatch(_ context.Context, j model.AnalysisJob, _ model.AnalysisBatchInput, _, _ string) (*model.AnalysisJob, bool, error) {
	j.Status = "completed"
	s.job = j
	return &j, true, nil
}
func (s *batchRouteStore) GetBatch(_ context.Context, id string) (*model.AnalysisJob, error) {
	if id != s.job.ID {
		return nil, nil
	}
	return &s.job, nil
}
func (s *batchRouteStore) ListBatches(context.Context, string, int, int) ([]model.AnalysisJob, error) {
	return []model.AnalysisJob{s.job}, nil
}
func (s *batchRouteStore) BatchItems(context.Context, string, int, int) ([]model.AnalysisJobItem, error) {
	return nil, nil
}
func (s *batchRouteStore) StopBatch(context.Context, string, string, string, bool) (*model.AnalysisJob, error) {
	return &s.job, nil
}

func TestDurableBatchRoutesValidationAndDisabledReads(t *testing.T) {
	campaign := uuid.NewString()
	store := &batchRouteStore{}
	analyzer := &preparedEvidenceAnalyzer{}
	campaigns := &mockCampaignStore{getByIDFn: func(context.Context, string) (*model.Campaign, error) { return &model.Campaign{ID: campaign}, nil }}
	ops := operations.NewEphemeral(operations.Config{BatchJobs: store, Analyzer: analyzer, AnalysisHistory: &preparationStore{}, Campaigns: campaigns})
	defer func() { _ = ops.Close(context.Background()) }()
	s := newTestServer(t, func(c *testServerConfig) { c.Operations = ops })
	defer func() { _ = s.Shutdown(context.Background()) }()
	request := func(method, path, body, key string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
		if key != "" {
			r.Header.Set("Idempotency-Key", key)
		}
		s.router.ServeHTTP(w, r)
		return w
	}
	for _, tc := range []struct {
		body, key string
		status    int
	}{{`{"mode":"bad"}`, "valid-key", 422}, {`{"mode":"missing","extra":true}`, "valid-key", 400}, {`{} {}`, "valid-key", 400}, {`{}`, "short", 400}, {`{"finding_ids":["invalid"]}`, "valid-key", 400}} {
		w := request("POST", "campaigns/"+campaign+"/analyze", tc.body, tc.key)
		if w.Code != tc.status {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	w := request("POST", "campaigns/"+campaign+"/analyze", "", "route-key")
	if w.Code != 202 || !strings.Contains(w.Body.String(), `"job_id"`) || analyzer.calls != 0 {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, path := range []string{"analysis-jobs/" + store.job.ID, "campaigns/" + campaign + "/analysis-jobs"} {
		if w := request("GET", path, "", ""); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if w := request("GET", "analysis-jobs/"+store.job.ID+"/items", "", ""); w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := request("GET", "analysis-jobs/"+uuid.NewString(), "", ""); w.Code != 404 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := request("GET", "analysis-jobs/invalid", "", ""); w.Code != 400 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := request("POST", "analysis-jobs/"+store.job.ID+"/cancel", "", ""); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	// A separate service can inspect the same durable records while disabled.
	disabled := operations.NewEphemeral(operations.Config{BatchJobs: store})
	defer func() { _ = disabled.Close(context.Background()) }()
	if j, err := disabled.BatchJob(context.Background(), store.job.ID); err != nil || j.Status != "completed" {
		t.Fatal(j, err)
	}
}

package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
)

type clusterRouteStore struct {
	operations.ResponseClusterStore
	run *model.ResponseClusterRun
}

func (s *clusterRouteStore) SaveResponseClusters(_ context.Context, r model.ResponseClusterRun, _ []model.ResponseClusterItem) error {
	s.run = &r
	return nil
}
func (s *clusterRouteStore) GetResponseCluster(_ context.Context, id string) (*model.ResponseClusterRun, error) {
	if s.run != nil && s.run.ID == id {
		return s.run, nil
	}
	return nil, nil
}
func (s *clusterRouteStore) ListResponseClusters(context.Context, string, int, int) ([]model.ResponseClusterRun, error) {
	if s.run == nil {
		return nil, nil
	}
	return []model.ResponseClusterRun{*s.run}, nil
}
func (s *clusterRouteStore) ResponseClusterItems(context.Context, string, int, int) ([]model.ResponseClusterItem, error) {
	return nil, nil
}

// Empty cohorts and history reads work with LLM entirely disabled.
func TestLocalResponseClusterRoutesAndStrictInput(t *testing.T) {
	cid := uuid.NewString()
	store := &clusterRouteStore{}
	ops := operations.NewEphemeral(operations.Config{ResponseClusters: store, Findings: &mockFindingStore{}, Campaigns: &mockCampaignStore{getByIDFn: func(context.Context, string) (*model.Campaign, error) { return &model.Campaign{ID: cid}, nil }}})
	defer func() { _ = ops.Close(context.Background()) }()
	s := newTestServer(t, func(c *testServerConfig) { c.Operations = ops })
	defer func() { _ = s.Shutdown(context.Background()) }()
	req := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body)))
		return w
	}
	for _, body := range []string{`null`, `[]`, `{} {}`, `{"extra":"CANARY_SECRET"}`, `{"seed":-1}`, `{"clusters":0}`, `{"clusters":9}`, `{"finding_ids":["secret"]}`, strings.Repeat(" ", 17<<10)} {
		w := req("POST", "campaigns/"+cid+"/response-clusters", body)
		if w.Code != 400 && w.Code != 422 {
			t.Fatal(w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "CANARY_SECRET") {
			t.Fatal("input leaked")
		}
	}
	if w := req("GET", "campaigns/"+cid+"/response-clusters", ""); w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	w := req("POST", "campaigns/"+cid+"/response-clusters", `{"seed":0}`)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	var r model.ResponseClusterRun
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if r.Status != "insufficient_data" || r.Selected != 0 || r.Seed != 0 {
		t.Fatal(r)
	}
	for _, path := range []string{"campaigns/" + cid + "/response-clusters", "response-clusters/" + r.ID} {
		if w := req("GET", path, ""); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if w := req("GET", "response-clusters/"+r.ID+"/items", ""); w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := req("GET", "response-clusters/"+uuid.NewString(), ""); w.Code != 404 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := req("GET", "response-clusters/invalid", ""); w.Code != 400 {
		t.Fatal(w.Code, w.Body.String())
	}
}

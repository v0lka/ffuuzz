package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
)

type recordingCounterMock struct {
	mockRecordingStore
	value int64
	err   error
}

func (m *recordingCounterMock) Count(context.Context) (int64, error) { return m.value, m.err }

type campaignCounterMock struct{ mockCampaignStore }

func (*campaignCounterMock) Count(_ context.Context, status string) (int64, error) {
	if status == "RUNNING" {
		return 75, nil
	}
	return 120, nil
}

type findingCounterMock struct{ mockFindingStore }

func (*findingCounterMock) Count(context.Context) (int64, error) { return 249, nil }

func TestDashboardSummaryCountsBeyondPagination(t *testing.T) {
	for _, fail := range []bool{false, true} {
		recordings := &recordingCounterMock{value: 103}
		if fail {
			recordings.err = errors.New("db unavailable")
		}
		srv := newTestServer(t, func(cfg *testServerConfig) {
			cfg.Recordings = recordings
			cfg.Campaigns = &campaignCounterMock{}
			cfg.Findings = &findingCounterMock{}
		})
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/dashboard/summary", nil))
		if fail {
			if w.Code != 500 {
				t.Fatalf("error status=%d", w.Code)
			}
			continue
		}
		var actual map[string]int64
		if err := json.Unmarshal(w.Body.Bytes(), &actual); err != nil {
			t.Fatal(err)
		}
		if w.Code != 200 || !reflect.DeepEqual(actual, map[string]int64{"recordings": 103, "campaigns": 120, "active_campaigns": 75, "findings": 249}) {
			t.Fatalf("summary: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestMutationCatalogMatchesEngine(t *testing.T) {
	srv := newTestServer(t)
	w := httptest.NewRecorder()
	srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/catalog/mutations", nil))
	var body struct {
		Categories []mutate.OperatorCategory `json:"categories"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	catalog := mutate.OperatorCatalog()
	if w.Code != 200 || len(body.Categories) != len(catalog) {
		t.Fatalf("catalog: %d %s", w.Code, w.Body.String())
	}
	for _, category := range body.Categories {
		var names []string
		for _, op := range category.Operators {
			names = append(names, op.Name)
		}
		if !reflect.DeepEqual(names, catalog[category.ID]) {
			t.Fatalf("stale category %s", category.ID)
		}
		if category.ID == "primitive" && category.EnabledField != "primitive_body" {
			t.Fatal("primitive must be explicit")
		}
		if category.ID == "seq" && !reflect.DeepEqual(category.Defaults, mutate.AllSeqOps) {
			t.Fatal("incorrect default sequence ops")
		}
		for _, op := range category.Operators {
			if op.Name == "invalid_number" && !reflect.DeepEqual(op.Requires, []string{"allow_malformed_json"}) {
				t.Fatal("malformed JSON must be explicit")
			}
		}
	}
}

// Every default advertised to the wizard must pass the shared draft validator.
func TestMutationCatalogDefaultsPassDraftValidation(t *testing.T) {
	srv := newTestServer(t)
	for _, category := range mutate.OperatorCategories() {
		if category.OperatorsField == "" {
			continue
		}
		t.Run(category.ID, func(t *testing.T) {
			cfg := baseValidConfig()
			selection, err := json.Marshal(map[string]any{category.EnabledField: true, category.OperatorsField: category.Defaults})
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(selection, &cfg.Mutations); err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest("POST", "/api/v1/campaigns/validate", strings.NewReader(string(body)))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			srv.router.ServeHTTP(response, request)
			if response.Code != 200 {
				t.Fatal("catalog defaults cannot be submitted", response.Code, response.Body.String())
			}
		})
	}
}

func TestValidateCampaignDraftHasNoPersistence(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		cfg := baseValidConfig()
		if invalid {
			cfg.Limits.MaxTests = 0
			cfg.Limits.DurationSec = 0
		}
		body, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		srv := newTestServer(t, func(config *testServerConfig) {
			config.Campaigns = &mockCampaignStore{createFn: func(context.Context, model.Campaign) error {
				t.Fatal("validation must not persist a campaign")
				return nil
			}}
		})
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/v1/campaigns/validate", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		srv.router.ServeHTTP(w, req)
		want := 200
		if invalid {
			want = 422
		}
		if w.Code != want {
			t.Fatalf("validation: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestCampaignDraftMatchesPersistedConfiguration(t *testing.T) {
	// Exercise normalization and advanced fields across the review/create boundary.
	cfg := baseValidConfig()
	cfg.Limits.EndpointWeights = []model.EndpointWeightOverride{{Method: "get", Path: "/api/items/123", Weight: 2}}
	cfg.Baseline.MaxAgeSeconds = 600
	cfg.Mutations.SchemaAware = true
	cfg.Mutations.AuthHMACKey = "local-fixture-key"
	cfg.Mutations.HeaderEndpointDictionary = map[string]map[string][]string{
		"GET /api/items/{_}": {"X-Fixture": {"one", "two"}},
	}
	cfg.Anomaly.DiffIgnoreJSONPaths = []string{"/timestamp"}
	cfg.ExtractionRules = []model.ExtractionRule{{Name: "session", Source: "header", Header: "X-Session", Regex: "(.*)"}}
	var saved *model.Campaign
	srv := newTestServer(t, func(config *testServerConfig) {
		config.Recordings = &mockRecordingStore{getByIDFn: func(context.Context, string, bool, int) (*model.RecordingSession, error) {
			return &model.RecordingSession{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}, nil
		}}
		config.Campaigns = &mockCampaignStore{createFn: func(_ context.Context, campaign model.Campaign) error {
			saved = &campaign
			return nil
		}}
	})
	request := func(path string, value any) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", path, strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		if path == "/api/v1/campaigns" {
			req.Header.Set("Idempotency-Key", t.Name())
		}
		response := httptest.NewRecorder()
		srv.router.ServeHTTP(response, req)
		return response
	}

	// Review must normalize without persisting, and repeated review must be stable.
	w := request("/api/v1/campaigns/validate", cfg)
	if w.Code != 200 || saved != nil {
		t.Fatalf("draft: status=%d persisted=%v body=%s", w.Code, saved != nil, w.Body.String())
	}
	var reviewed model.CampaignConfig
	if err := json.Unmarshal(w.Body.Bytes(), &reviewed); err != nil {
		t.Fatal(err)
	}
	want := cfg
	want.Limits.EndpointWeights = []model.EndpointWeightOverride{{Method: "GET", Path: "/api/items/{_}", Weight: 2}}
	if !reflect.DeepEqual(reviewed, want) {
		t.Fatal("review changed advanced fields or did not normalize endpoint weights")
	}
	w = request("/api/v1/campaigns/validate", reviewed)
	var repeated model.CampaignConfig
	if err := json.Unmarshal(w.Body.Bytes(), &repeated); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || !reflect.DeepEqual(reviewed, repeated) || saved != nil {
		t.Fatal("repeated review must be stable and must not create a campaign")
	}

	// Creation stores exactly the reviewed config and leaves execution explicit.
	w = request("/api/v1/campaigns", createCampaignRequest{Name: "Reviewed campaign", RecordingIDs: []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}, Config: reviewed})
	done := pollCampaignReceipt(t, srv, decodeCampaignReceipt(t, w).ID)
	if done.Status != "COMPLETED" || saved == nil {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	if saved.Status != model.CampaignCreated || !reflect.DeepEqual(saved.Config, reviewed) {
		t.Fatal("created campaign must retain the reviewed config without starting")
	}
}

func (m *findingCounterMock) CountAnalysis(context.Context, string) (int64, int64, error) {
	return 103, 205, nil
}

func TestCampaignAnalysisProgressBeyondPageLimit(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	srv := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Findings = &findingCounterMock{}
		cfg.Campaigns = &mockCampaignStore{getByIDFn: func(context.Context, string) (*model.Campaign, error) { return &model.Campaign{ID: id}, nil }}
	})
	w := httptest.NewRecorder()
	srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/campaigns/"+id+"/analysis-progress", nil))
	var actual struct {
		Analyzed int  `json:"analyzed"`
		Total    int  `json:"total"`
		Running  bool `json:"running"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &actual); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || actual.Analyzed != 103 || actual.Total != 205 || actual.Running {
		t.Fatalf("progress: %d %s", w.Code, w.Body.String())
	}
}

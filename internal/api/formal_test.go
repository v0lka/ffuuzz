package api

import (
	"context"
	"encoding/json"
	"math"
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

func TestFormalConfigValidationAndFilters(t *testing.T) {
	for _, invalid := range []model.AnomalyConfig{{LatencyMultiplier: math.NaN()}, {LatencyMultiplier: 1}, {LatencyMultiplier: math.Inf(1)}, {LatencyMinDeltaMs: -1}, {ResponseSizePercent: -1}, {ResponseSizeStdDev: math.Inf(1)}, {ResponseSizeMinDelta: -1}, {RegexPatterns: []string{"["}}, {RegexPatterns: []string{strings.Repeat("a", 4097)}}, {DiffIgnoreJSONPaths: []string{"bad"}}, {ReflectionMarker: "short"}, {StatusCodeWhitelist: []int{600}}, {StatusCodeBlacklist: []int{99}}} {
		cfg := baseValidConfig()
		cfg.Anomaly = invalid
		if validateCampaignConfig(&cfg) == nil {
			t.Fatalf("invalid config accepted: %+v", invalid)
		}
	}
	for _, typ := range []model.FindingType{model.FindingStatusCodeChange, model.FindingResponseSize, model.FindingHeaderChange, model.FindingResponseDiff, model.FindingConnectionError, model.FindingOpenRedirect, model.FindingReflection} {
		if _, _, err := operations.NormalizeFilter(operations.FindingFilter{Type: string(typ)}); err != nil {
			t.Fatalf("API cannot filter %s", typ)
		}
	}
	cfg := baseValidConfig()
	cfg.Anomaly = model.AnomalyConfig{LatencyMultiplier: 3, RegexPatterns: []string{"fatal"}, DiffIgnoreJSONPaths: []string{"/time"}, ReflectionMarker: "ffuuzz_marker", StatusCodeWhitelist: []int{200, 201}}
	if err := validateCampaignConfig(&cfg); err != nil {
		t.Fatal(err)
	}
}

func TestFormalCampaignStatsJSON(t *testing.T) {
	srv := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Campaigns = &mockCampaignStore{getByIDFn: func(_ context.Context, id string) (*model.Campaign, error) { return &model.Campaign{ID: id}, nil }}
		cfg.Findings = &mockFindingStore{countByTypeFn: func(context.Context, string) (map[model.FindingType]int, error) {
			return map[model.FindingType]int{model.FindingStatusCodeChange: 1, model.FindingResponseSize: 2, model.FindingHeaderChange: 3, model.FindingResponseDiff: 4, model.FindingConnectionError: 5, model.FindingOpenRedirect: 6, model.FindingReflection: 7}, nil
		}}
	})
	w := httptest.NewRecorder()
	srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/campaigns/11111111-1111-1111-1111-111111111111/stats", nil))
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var result map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]float64{"status_code_changes": 1, "response_size_changes": 2, "header_changes": 3, "response_diffs": 4, "connection_errors": 5, "open_redirects": 6, "reflections": 7} {
		if result[key] != value {
			t.Fatalf("%s=%v want %g", key, result[key], value)
		}
	}
}

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

type baselineTestReader struct {
	snapshots []model.BaselineSnapshot
	err       error
	campaign  string
	key       string
	limit     int
	offset    int
}

func (r *baselineTestReader) Get(_ context.Context, campaign, key string) (*model.BaselineSnapshot, error) {
	r.campaign, r.key = campaign, key
	if r.err != nil || len(r.snapshots) == 0 {
		return nil, r.err
	}
	return &r.snapshots[0], nil
}

func (r *baselineTestReader) List(_ context.Context, campaign string, limit, offset int) ([]model.BaselineSnapshot, error) {
	r.campaign, r.limit, r.offset = campaign, limit, offset
	return r.snapshots, r.err
}

func apiBaseline() model.BaselineSnapshot {
	now := time.Now().UTC().Add(-time.Second)
	return model.BaselineSnapshot{SchemaVersion: 1, Source: "live_control", CampaignID: "11111111-1111-1111-1111-111111111111", RequestKey: strings.Repeat("a", 64), TargetHash: strings.Repeat("b", 64), ContextHash: (model.CampaignConfig{}).BaselineContextHash(), PrefixLength: 1, MeasuredAt: now, ExpiresAt: now.Add(time.Minute), Quality: "ready", SampleCount: 3, StatusCodes: []int{200}, LatencyMs: &model.BaselineMetric{}, ResponseSize: &model.BaselineMetric{}}
}

func TestBaselineAPIShowsMeasurementsExpiryAndScopedPagination(t *testing.T) {
	current := apiBaseline()
	// Serve measured zero tails explicitly while retaining legacy snapshot support.
	p90, p99 := 0.0, 0.0
	current.LatencyMs.P90, current.LatencyMs.P99 = &p90, &p99
	current.ResponseSize.P90, current.ResponseSize.P99 = &p90, &p99
	current.StatisticsVersion = model.BaselineStatisticsVersion
	current.StatusDistribution = []model.BaselineStatusFrequency{{StatusCode: 200, Count: 3}}
	expired := apiBaseline()
	expired.MeasuredAt = time.Now().Add(-time.Hour)
	expired.ExpiresAt = expired.MeasuredAt.Add(time.Minute)
	reader := &baselineTestReader{snapshots: []model.BaselineSnapshot{current, expired}}
	srv := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Baselines = reader
		cfg.Campaigns = &mockCampaignStore{getByIDFn: func(_ context.Context, id string) (*model.Campaign, error) { return &model.Campaign{ID: id}, nil }}
	})
	w := httptest.NewRecorder()
	srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/campaigns/"+current.CampaignID+"/baselines?limit=12&offset=7", nil))
	var views []baselineView
	if err := json.Unmarshal(w.Body.Bytes(), &views); err != nil || w.Code != 200 || len(views) != 2 || !views[0].Current || views[1].Current || views[0].SampleCount != 3 || reader.campaign != current.CampaignID || reader.limit != 12 || reader.offset != 7 {
		t.Fatal(w.Code, w.Body.String(), err, reader)
	}
	if views[0].StatisticsVersion != 1 || views[0].LatencyMs.P90 == nil || *views[0].LatencyMs.P90 != 0 || views[0].StatusDistribution[0].Count != 3 || views[1].LatencyMs.P90 != nil {
		t.Fatal("API confused new measurements with legacy history", w.Body.String())
	}
	w = httptest.NewRecorder()
	srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/campaigns/"+current.CampaignID+"/baselines/"+current.RequestKey, nil))
	var view baselineView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || w.Code != 200 || !view.Current || reader.key != current.RequestKey || view.RequestKey != current.RequestKey {
		t.Fatal(w.Code, w.Body.String(), err)
	}
	if view.ResponseSize.P99 == nil || *view.ResponseSize.P99 != 0 || view.StatusDistribution[0].Count != 3 {
		t.Fatal("detail response lost statistics", w.Body.String())
	}
}

func TestBaselineAPINotFoundUnavailableInvalidAndStoreFailure(t *testing.T) {
	for _, kind := range []string{"empty", "missing_snapshot", "missing_campaign", "no_store", "store_failure", "invalid_key", "invalid_campaign"} {
		t.Run(kind, func(t *testing.T) {
			reader := &baselineTestReader{}
			if kind == "store_failure" {
				reader.err = errors.New("db offline")
			}
			srv := newTestServer(t, func(cfg *testServerConfig) {
				if kind != "no_store" {
					cfg.Baselines = reader
				}
				cfg.Campaigns = &mockCampaignStore{getByIDFn: func(_ context.Context, id string) (*model.Campaign, error) {
					if kind == "missing_campaign" {
						return nil, nil
					}
					return &model.Campaign{ID: id}, nil
				}}
			})
			path := "/api/v1/campaigns/11111111-1111-1111-1111-111111111111/baselines"
			want := 204
			switch kind {
			case "missing_snapshot":
				path += "/" + strings.Repeat("a", 64)
				want = 404
			case "missing_campaign":
				want = 404
			case "no_store":
				want = 503
			case "store_failure":
				want = 500
			case "invalid_key":
				path += "/secret-value"
				want = 400
			case "invalid_campaign":
				path = "/api/v1/campaigns/invalid/baselines"
				want = 400
			}
			w := httptest.NewRecorder()
			srv.router.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
			if w.Code != want {
				t.Fatal(w.Code, w.Body.String(), want)
			}
		})
	}
}

func TestBaselineConfigurationMaxAgeValidationAndDefault(t *testing.T) {
	for _, seconds := range []int{-1, 0, 1, 900, 86400, 86401} {
		config := model.CampaignConfig{Target: model.TargetURL{BaseURL: "https://target.test"}, Limits: model.CampaignLimits{Workers: 1, RPS: 1, MaxTests: 1, ReqTimeoutMs: 1000}, Baseline: model.BaselineConfig{MaxAgeSeconds: seconds}}
		err := validateCampaignConfig(&config)
		if (err != nil) != (seconds < 0 || seconds > 86400) {
			t.Fatal(seconds, err)
		}
	}
	if (model.BaselineConfig{}).MaxAge() != 15*time.Minute {
		t.Fatal("legacy campaigns lost default max age")
	}
	base := model.CampaignConfig{Anomaly: model.AnomalyConfig{DiffIgnoreJSONPaths: []string{"/a", "/b"}}}
	equivalent := model.CampaignConfig{Baseline: model.BaselineConfig{MaxAgeSeconds: 900}, ExtractionRules: []model.ExtractionRule{}, Anomaly: model.AnomalyConfig{DiffIgnoreJSONPaths: []string{"/b", "/a"}}}
	if base.BaselineContextHash() != equivalent.BaselineContextHash() {
		t.Fatal("equivalent empty rules/default max age/path order invalidated baseline")
	}
}

func TestBaselineAPIInvalidatesChangedReplayPolicyAndRemovedRecording(t *testing.T) {
	snapshot := apiBaseline()
	snapshot.RecordingID = "recording"
	for _, kind := range []string{"target", "timeout", "redirect", "extraction", "ignore_paths", "max_age", "recording_removed"} {
		t.Run(kind, func(t *testing.T) {
			campaign := &model.Campaign{ID: snapshot.CampaignID, RecordingIDs: []string{"recording"}}
			switch kind {
			case "target":
				campaign.Config.Target.BaseURL = "https://different.test"
			case "timeout":
				campaign.Config.Limits.ReqTimeoutMs = 37
			case "redirect":
				campaign.Config.Anomaly.DetectRedirects = true
			case "extraction":
				campaign.Config.ExtractionRules = []model.ExtractionRule{{Name: "new-rule"}}
			case "ignore_paths":
				campaign.Config.Anomaly.DiffIgnoreJSONPaths = []string{"/volatile"}
			case "max_age":
				campaign.Config.Baseline.MaxAgeSeconds = 37
			case "recording_removed":
				campaign.RecordingIDs = nil
			}
			reader := &baselineTestReader{snapshots: []model.BaselineSnapshot{snapshot}}
			srv := newTestServer(t, func(cfg *testServerConfig) {
				cfg.Baselines = reader
				cfg.Campaigns = &mockCampaignStore{getByIDFn: func(context.Context, string) (*model.Campaign, error) { return campaign, nil }}
			})
			w := httptest.NewRecorder()
			srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/campaigns/"+snapshot.CampaignID+"/baselines/"+snapshot.RequestKey, nil))
			var view baselineView
			if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || w.Code != 200 || view.Current || view.CurrentReason == "" || !view.MeasuredAt.Equal(snapshot.MeasuredAt) {
				t.Fatal(w.Code, w.Body.String(), err)
			}
		})
	}
}

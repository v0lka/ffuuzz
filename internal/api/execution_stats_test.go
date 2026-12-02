package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"ffuuzz/internal/model"
)

func TestCampaignStatsExposeMeasuredExecutionAndLegacyAvailability(t *testing.T) {
	for _, available := range []bool{false, true} {
		want := model.ExecutionStats{Available: available}
		if available {
			want.TasksAttempted = 4
			want.MutationsSkipped = 2
			want.RequestsAttempted = 26
			want.RequestsSent = 25
			want.RequestErrors = 1
			want.AdaptiveRate = model.AdaptiveRateStats{Enabled: true, CeilingRPS: 50, CurrentRPS: 25, Reductions: 1, ControlSamples: 9, LastReason: "control_latency"}
			want.Corpus = model.CorpusStats{Available: true, Closed: true, Sessions: 200, SnapshotBytes: 1000000, CacheLimitBytes: 8192, PeakCachedBytes: 8000, Loads: 20, CacheHits: 30, Waits: 2}
			want.Artifacts = model.ArtifactPipelineStats{Available: true, Closed: true, LimitFiles: 16, LimitBytes: 16 << 20, Accepted: 20, Published: 19, Failed: 1, Rejected: 2, PeakPending: 8, PeakPendingBytes: 1000000, Waits: 3, Batches: 5, PeakBatch: 8}
		}
		srv := newTestServer(t, func(cfg *testServerConfig) {
			cfg.Campaigns = &mockCampaignStore{getByIDFn: func(_ context.Context, id string) (*model.Campaign, error) {
				return &model.Campaign{ID: id, TestsDone: 4, Execution: want}, nil
			}}
		})
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/campaigns/11111111-1111-1111-1111-111111111111/stats", nil))
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		var got model.CampaignStats
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Execution != want || got.TestsTotal != 4 {
			t.Fatalf("changed counters or legacy API: %+v", got)
		}
	}
}

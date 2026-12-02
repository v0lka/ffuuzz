package engine

import (
	"context"
	"encoding/json"
	"testing"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

// A real planner must honor zero even when sequence operators are enabled.
func TestExplicitZeroSequenceShareUsesTargetedTasks(t *testing.T) {
	for _, wire := range []string{`{"sequence_share":0}`, `{}`} {
		t.Run(wire, func(t *testing.T) {
			var cfg model.CampaignConfig
			if err := json.Unmarshal([]byte(`{"mutations":{"sequence":true,"sequence_operators":["swap"],"intensity":1},"limits":`+wire+`}`), &cfg); err != nil {
				t.Fatal(err)
			}
			cfg.Limits.Workers = 1
			cfg.Limits.MaxTests = 1
			cfg.Limits.ReqTimeoutMs = 1000
			seeds := []model.RecordingSession{{ID: "seed", Entries: []model.Exchange{
				{Request: model.RequestData{Method: "GET", Path: "/a", BodyTruncated: true}},
				{Request: model.RequestData{Method: "GET", Path: "/b", BodyTruncated: true}},
			}}}
			planner, err := NewEndpointPlanner(seeds, nil, 0, 1)
			if err != nil {
				t.Fatal(err)
			}
			store := &executionCampaignStore{mockCampaignStore: &mockCampaignStore{}}
			e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
			e.runCampaign(context.Background(), "campaign", cfg, seeds, nil, planner)
			want := int64(1)
			if wire == `{}` {
				want = 3
			}
			if store.snapshot.MutationAttempts != want {
				t.Fatal("unexpected mutation mode", store.snapshot.MutationAttempts, want)
			}
		})
	}
}

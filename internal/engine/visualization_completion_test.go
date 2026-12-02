package engine

import (
	"context"
	"testing"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

type visualizationCompletionStore struct {
	mockCampaignStore
	terminal model.ExecutionStats
	calls    int
}

func (s *visualizationCompletionStore) CompleteRun(_ context.Context, _ string, _ model.CampaignStatus, stats model.ExecutionStats, _ string) error {
	s.terminal = stats
	s.calls++
	return nil
}

// Late commit acknowledgements contribute before the terminal snapshot is frozen.
func TestTerminalVisualizationIncludesReconciledFinding(t *testing.T) {
	q := newCompletionQueue()
	store := &uncertainFindingStore{offline: true}
	counters := 0
	campaigns := &visualizationCompletionStore{mockCampaignStore: mockCampaignStore{incrementTestsFn: func(_ context.Context, _ string, _ int) error { counters++; return nil }}}
	tracker := &executionTracker{}
	tracker.beginVisualization(nil, time.Now())
	w := NewWorker(WorkerConfig{RunID: "run", CampaignID: "campaign", Findings: store, Campaigns: campaigns, Triager: triage.NewTriager(), Artifacts: &mockArtifactStore{}, ArtifactWriter: func(context.Context, string, []byte) error { return nil }, execution: tracker, completions: q, Logger: zerolog.Nop()})
	if err := w.processorForTest().handleHit(context.Background(), anomaly.AnomalyHit{Type: model.FindingRegexMatch, Method: "GET"}, model.RecordingSession{}, nil, "/", 1, nil); err == nil {
		t.Fatal("uncertain insert hidden")
	}
	e := NewEngine(campaigns, store, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
	e.completions = q
	active := &campaignRuntime{run: &model.CampaignRun{ID: "run"}, execution: tracker, cancel: func(error) {}}
	e.running["campaign"] = active
	if err := e.completeCampaign(context.Background(), "campaign", active, model.CampaignFailed, model.CampaignRunning); err == nil {
		t.Fatal("completion ignored pending metadata")
	}
	// Run cleanup may finish while its durable completion still owns the tracker.
	r := &campaignExecution{execution: tracker, cancelDeadline: func() {}, cancel: func() {}, finishStats: func() error { return nil }, releaseTraffic: func() error { return nil }}
	r.close()
	if tracker.visual() == nil {
		t.Fatal("cleanup froze pending finding totals")
	}
	store.offline = false
	_ = q.Flush(context.Background())
	if err := q.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := campaigns.terminal.Visualization
	if campaigns.calls != 1 || counters != 0 || got == nil || got.FindingsTotal != 1 || got.Points[len(got.Points)-1].FindingsTotal != 1 {
		t.Fatal(campaigns.calls, counters, got)
	}
	if tracker.visual() != nil {
		t.Fatal("terminal snapshot retained a live tracker")
	}
}

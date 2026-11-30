package operations

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

func TestCampaignStatusUsesExactDeltaAtLargeLifetimeBaseline(t *testing.T) {
	// Subtract before float conversion so lifetime rounding cannot change run speed.
	const baseline int64 = 1<<53 + 1
	const completed int64 = 50
	start := time.Unix(1700000000, 0)
	end := start.Add(10 * time.Second)
	campaign := model.Campaign{
		ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Status: model.CampaignFinished,
		TestsDone: baseline + completed, RunTestsStart: baseline,
		StartedAt: &start, FinishedAt: &end,
	}
	service := NewEphemeral(Config{Campaigns: rateCampaignStore{campaign: campaign}, Findings: rateFindingStore{}})
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	status, err := service.CampaignStatus(context.Background(), campaign.ID)
	if err != nil {
		t.Fatal(err)
	}
	if status.Stats.TestsTotal != baseline+completed || status.Campaign.TestsDone != baseline+completed || status.Campaign.RunTestsStart != baseline {
		t.Fatal("lifetime counter or run baseline was narrowed", status)
	}
	if status.Stats.TestsPerSec != 5 {
		t.Fatalf("latest-run rate = %v, want 50/10", status.Stats.TestsPerSec)
	}
}

func TestCampaignProgressKeepsLargeCounterAsJSONNumber(t *testing.T) {
	// The public progress field remains a JSON number above the 32-bit int limit.
	const completed int64 = 1<<31 + 17
	service, store, input := progressService(t)
	store.mu.Lock()
	store.c.Status, store.c.TestsDone = model.CampaignFinished, completed
	store.mu.Unlock()
	result, err := service.WatchProgress(context.Background(), input, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Snapshot.Terminal || result.Snapshot.TestsDone != completed {
		t.Fatal("progress lost the terminal lifetime counter", result)
	}
	data, err := json.Marshal(result.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	if got, want := string(wire["tests_done"]), strconv.FormatInt(completed, 10); got != want {
		t.Fatalf("tests_done JSON = %s, want unquoted %s", got, want)
	}
}

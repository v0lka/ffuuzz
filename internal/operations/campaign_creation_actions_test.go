package operations

import (
	"context"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

type creationSnapshotStore struct {
	CampaignStore
	entered chan struct{}
	release chan struct{}
	saved   chan model.Campaign
}

func (s creationSnapshotStore) Create(ctx context.Context, c model.Campaign) error {
	close(s.entered)
	select {
	case <-s.release:
		s.saved <- c
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// A caller can edit its next draft while the accepted database write is still pending.
func TestAcceptedCampaignCreationOwnsItsConfiguration(t *testing.T) {
	store := creationSnapshotStore{entered: make(chan struct{}), release: make(chan struct{}), saved: make(chan model.Campaign, 1)}
	service := NewEphemeral(Config{Campaigns: store, Recordings: &creationRecordingStore{}})
	var once sync.Once
	release := func() { once.Do(func() { close(store.release) }) }
	t.Cleanup(func() { release(); _ = service.Close(context.Background()) })
	in := CreateCampaignAction{RequestKey: "owned-draft", Name: "original", RecordingIDs: []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}, Config: creationConfig()}
	in.Config.Anomaly.RegexPatterns = []string{"before"}
	accepted, err := service.SubmitCampaignCreate(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-store.entered:
	case <-time.After(time.Second):
		t.Fatal("creation did not start")
	}
	in.Config.Anomaly.RegexPatterns[0] = "after"
	in.RecordingIDs[0] = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	release()
	select {
	case saved := <-store.saved:
		if saved.ID != accepted.ResourceID || saved.Config.Anomaly.RegexPatterns[0] != "before" || saved.RecordingIDs[0] != "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" {
			t.Fatal("caller changed accepted inputs", saved.ID, saved.Config.Anomaly.RegexPatterns, saved.RecordingIDs)
		}
	case <-time.After(time.Second):
		t.Fatal("accepted write did not drain")
	}
}

// Moving the MCP command into application code must retain preexisting key fingerprints.
func TestCampaignCreationRetainsHistoricalMCPReceipts(t *testing.T) {
	in := CreateCampaignAction{RequestKey: "historical-create", Name: "original", RecordingIDs: []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}, Config: creationConfig()}
	// This is the former mcp.CreateAction layout, independently encoded by operationSpec.
	old := struct {
		RequestKey   string               `json:"request_key"`
		Name         string               `json:"name"`
		RecordingIDs []string             `json:"recording_ids"`
		Config       model.CampaignConfig `json:"config"`
	}{in.RequestKey, in.Name, in.RecordingIDs, in.Config}
	receipt, err := newOperation(in.RequestKey, "create_campaign", old)
	if err != nil {
		t.Fatal(err)
	}
	receipt.Status, receipt.ResourceID = "COMPLETED", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	ledger := NewMemoryLedger()
	if _, _, err := ledger.Claim(context.Background(), receipt); err != nil {
		t.Fatal(err)
	}
	// Missing stores model deleted resources and unavailable historical backends.
	service := NewEphemeral(Config{Ledger: ledger})
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	original, err := service.SubmitCampaignCreate(context.Background(), in)
	if err != nil || original.ID != receipt.ID || original.ResourceID != receipt.ResourceID || original.Status != "COMPLETED" {
		t.Fatal("historical receipt was reinterpreted", original, err)
	}
}

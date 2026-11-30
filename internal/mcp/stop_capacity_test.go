package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

type crawlStopTestLedger struct {
	*operations.MemoryLedger
	unavailable atomic.Bool
}

func (l *crawlStopTestLedger) Lookup(ctx context.Context, key string) (*operations.Operation, error) {
	if l.unavailable.Load() {
		return nil, errors.New("journal unavailable")
	}
	return l.MemoryLedger.Lookup(ctx, key)
}

type crawlStopTestControls struct {
	operations.RunControls
	receiptID string
	requests  atomic.Int32
}

func (c *crawlStopTestControls) Pending(context.Context) ([]model.RunControl, error) { return nil, nil }

func (c *crawlStopTestControls) Request(_ context.Context, kind, resource, run string) (*model.RunControl, error) {
	c.requests.Add(1)
	return &model.RunControl{ID: c.receiptID, Kind: kind, ResourceID: resource, RunID: run, Requested: true}, nil
}

func TestSDKStopCrawlBypassesJournalWithoutKey(t *testing.T) {
	ctx := context.Background()
	ledger := &crawlStopTestLedger{MemoryLedger: operations.NewMemoryLedger()}
	controls := &crawlStopTestControls{receiptID: uuid.NewString()}
	service := operations.NewEphemeral(operations.Config{Ledger: ledger, RunControls: controls})
	t.Cleanup(func() { _ = service.Close(ctx) })
	c := client(t, New(service))
	id := uuid.NewString()
	// Seed a receipt using the original wire encoding, including the caller's UUID spelling.
	legacy := struct {
		CrawlID    string `json:"crawl_id"`
		RequestKey string `json:"request_key"`
	}{strings.ToUpper(id), "old-crawl-stop"}
	previous, err := service.Submit(ctx, legacy.RequestKey, "stop_crawl", legacy, func(context.Context) (string, error) { return id, nil })
	if err != nil {
		t.Fatal(err)
	}
	waitOperation(t, c, previous.ID)
	if got := output(t, call(t, c, "stop_crawl", legacy)); got["id"] != previous.ID {
		t.Fatal("lost historical receipt", got)
	}
	if r := call(t, c, "stop_crawl", operations.CrawlStopAction{CrawlID: id, RequestKey: legacy.RequestKey}); !r.IsError {
		t.Fatal("legacy fingerprint accepted different UUID spelling")
	}
	ledger.unavailable.Store(true)
	for _, args := range []any{
		map[string]any{"crawl_id": id},
		map[string]any{"crawl_id": id, "request_key": ""},
	} {
		got := output(t, call(t, c, "stop_crawl", args))
		if got["id"] != controls.receiptID || got["run_id"] != id || got["status"] != "COMPLETED" {
			t.Fatal("missing durable cancellation receipt", got)
		}
	}
	for _, key := range []any{legacy.RequestKey, nil, 1} {
		if r := call(t, c, "stop_crawl", map[string]any{"crawl_id": id, "request_key": key}); !r.IsError {
			t.Fatalf("unexpected success for key %v", key)
		}
	}
	if calls := controls.requests.Load(); calls != 2 {
		t.Fatalf("reserved control was invoked %d times, want 2", calls)
	}
}

// Actual MCP dispatch must retain stop capacity while all ordinary slots are busy.
func TestSDKStopsRemainAvailableUnderOperationLoad(t *testing.T) {
	s, campaigns, _, crawls := fixture(t)
	c := client(t, s)
	started := make(chan struct{}, 8)
	for i := range 8 {
		_, err := testService(s).Submit(context.Background(), fmt.Sprint("load-", i), "test_load", nil, func(ctx context.Context) (string, error) {
			started <- struct{}{}
			<-ctx.Done()
			return "", ctx.Err()
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for range 8 {
		<-started
	}
	campaignID, crawlID := uuid.NewString(), uuid.NewString()
	campaigns.rows[campaignID] = model.Campaign{ID: campaignID, Status: model.CampaignRunning}
	crawls.jobs[crawlID] = model.CrawlJob{ID: crawlID, Status: model.CrawlRunning}

	for _, action := range []struct {
		name string
		args any
	}{
		{"stop_campaign", CampaignAction{CampaignID: campaignID, RequestKey: "stop-busy-campaign"}},
		{"stop_crawl", map[string]any{"crawl_id": crawlID, "request_key": "stop-busy-crawl"}},
	} {
		first := output(t, call(t, c, action.name, action.args))
		waitOperation(t, c, first["id"].(string))
		if again := output(t, call(t, c, action.name, action.args)); again["id"] != first["id"] {
			t.Fatal("stop retry did not reuse its receipt", again)
		}
	}
	campaigns.mu.Lock()
	stops := campaigns.stops
	campaigns.mu.Unlock()
	job, err := crawls.Get(context.Background(), crawlID)
	if err != nil || job.Status != model.CrawlStopped || stops != 1 {
		t.Fatal("stop did not reach the active resource", job, stops, err)
	}
}

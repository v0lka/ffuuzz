package db

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"ffuuzz/internal/model"
)

// The capacity boundary is isolated so failed tests cannot exhaust other fixtures.
func TestLiveRunCancellationAtFullQuotasAndBlockedWriters(t *testing.T) {
	raw, err := sqlx.Connect("postgres", migrationFixture(t, 41))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := raw.Close(); err != nil {
			t.Error(err)
		}
	}()
	d := &Database{DB: raw}
	ctx := context.Background()
	store := d.NewRunControlStore()
	now := time.Now().UTC()
	crawl := model.CrawlJob{ID: uuid.NewString(), Status: model.CrawlRunning, CreatedAt: now, UpdatedAt: now}
	if err := NewCrawlStore(raw).Create(ctx, crawl); err != nil {
		t.Fatal(err)
	}
	grpcID := uuid.NewString()
	data, _ := json.Marshal(model.GRPCCampaign{ID: grpcID, Status: "RUNNING"})
	if err := NewGRPCHistoryStore(raw).Save(ctx, model.GRPCObject{ID: grpcID, Kind: "campaign", Status: "RUNNING", CreatedAt: now, Data: data}); err != nil {
		t.Fatal(err)
	}
	// A control update must remain independent of every quota lock and budget limit.
	if _, err := raw.Exec(`UPDATE storage_budget SET max_rows=GREATEST(used_rows,1),max_bytes=GREATEST(used_bytes,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE control_budget SET max_rows=GREATEST(used_rows,1),max_bytes=GREATEST(used_bytes,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE run_control_budget SET max_rows=used_rows`); err != nil {
		t.Fatal(err)
	}
	rejected := crawl
	rejected.ID = uuid.NewString()
	if err := NewCrawlStore(raw).Create(ctx, rejected); !errors.Is(err, model.ErrStorageLimit) {
		t.Fatal("new execution admitted without capacity", err)
	}
	lock, err := raw.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback() }()
	for _, table := range []string{"storage_budget", "control_budget", "run_control_budget"} {
		if _, err := lock.Exec(`SELECT id FROM ` + table + ` FOR UPDATE`); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ kind, id string }{{"crawl", crawl.ID}, {"grpc", grpcID}} {
		bounded, cancel := context.WithTimeout(ctx, time.Second)
		first, err := store.Request(bounded, tc.kind, tc.id, tc.id)
		cancel()
		if err != nil || first == nil || !first.Requested {
			t.Fatal("stop blocked by a quota", first, err)
		}
		second, err := store.Request(ctx, tc.kind, tc.id, tc.id)
		if err != nil || second.ID != first.ID {
			t.Fatal("retry changed receipt", second, err)
		}
		wrong, err := store.Request(ctx, tc.kind, uuid.NewString(), tc.id)
		if err != nil || wrong != nil {
			t.Fatal("cross-resource stop", wrong, err)
		}
	}
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	// Terminal writes close the reservation, and retry never reopens a run.
	crawl.Status = model.CrawlStopped
	crawl.CompletedAt = &now
	if err := NewCrawlStore(raw).Update(ctx, crawl); err != nil {
		t.Fatal(err)
	}
	stopped, err := store.Request(ctx, "crawl", crawl.ID, crawl.ID)
	if err != nil || !stopped.Closed {
		t.Fatal(stopped, err)
	}
}

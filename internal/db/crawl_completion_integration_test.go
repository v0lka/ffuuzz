package db

import (
	"context"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

// Terminal completion resolves a missing or uncertain startup INSERT using the same ID.
func TestLiveCrawlCompletionCreatesAndRetainsTerminalReceipt(t *testing.T) {
	d := performanceDatabase(t)
	store := NewCrawlStore(d.DB)
	now := time.Now().UTC()
	job := model.CrawlJob{ID: uuid.NewString(), Status: model.CrawlStopped, CreatedAt: now, UpdatedAt: now, CompletedAt: &now, Partial: true}
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM crawl_jobs WHERE id=$1`, job.ID) })
	for range 2 {
		if err := store.Update(context.Background(), job); err != nil {
			t.Fatal(err)
		}
	}
	saved, err := store.GetByID(context.Background(), job.ID)
	if err != nil || saved == nil || saved.Status != model.CrawlStopped || saved.CompletedAt == nil || !saved.CompletedAt.Equal(now) {
		t.Fatal("startup completion was lost", saved, err)
	}
}

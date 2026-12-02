package db

import (
	"context"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

func TestLiveCampaignRestartClearsCompletionAndKeepsHistory(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	store := NewCampaignStore(d.DB, zerolog.Nop())
	for _, status := range []model.CampaignStatus{model.CampaignCreated, model.CampaignStopped, model.CampaignFinished, model.CampaignFailed} {
		t.Run(string(status), func(t *testing.T) {
			id := uuid.NewString()
			old := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
			if _, err := d.DB.Exec("INSERT INTO campaigns(id,name,status,started_at,finished_at,tests_done,findings_total) VALUES($1,'restart',$2,$3,$3,17,2)", id, status, old); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = d.DB.Exec("DELETE FROM campaigns WHERE id=$1", id) })
			// A stale writer cannot clear timestamps or change counters.
			ok, err := store.UpdateStatus(ctx, id, model.CampaignRunning, model.CampaignStarting)
			if err != nil || ok {
				t.Fatal(ok, err)
			}
			c, err := store.GetByID(ctx, id)
			if err != nil || c.FinishedAt == nil || !c.FinishedAt.Equal(old) {
				t.Fatal(c, err)
			}
			var before int64
			if err := d.DB.GetContext(ctx, &before, "SELECT used_bytes FROM storage_budget WHERE id"); err != nil {
				t.Fatal(err)
			}
			ok, err = store.UpdateStatus(ctx, id, status, model.CampaignStarting)
			if err != nil || !ok {
				t.Fatal(ok, err)
			}
			// The new run baseline must not charge operational updates against evidence storage.
			var after int64
			if err := d.DB.GetContext(ctx, &after, "SELECT used_bytes FROM storage_budget WHERE id"); err != nil || after != before {
				t.Fatal("restart changed the logical quota", before, after, err)
			}
			c, err = store.GetByID(ctx, id)
			if err != nil || c.FinishedAt != nil || c.StartedAt == nil || !c.StartedAt.After(old) || c.Progress.TestsDone != 17 || c.Progress.FindingsTotal != 2 || c.RunTestsStart != 17 {
				t.Fatal(c, err)
			}
			if err := store.IncrementTests(ctx, id, 3); err != nil {
				t.Fatal(err)
			}
			for _, pair := range [][2]model.CampaignStatus{{model.CampaignStarting, model.CampaignRunning}, {model.CampaignRunning, model.CampaignFinished}} {
				if ok, err := store.UpdateStatus(ctx, id, pair[0], pair[1]); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			c, err = store.GetByID(ctx, id)
			if err != nil || c.FinishedAt == nil || c.FinishedAt.Before(*c.StartedAt) || c.Progress.TestsDone != 20 || c.RunTestsStart != 17 {
				t.Fatal(c, err)
			}
		})
	}
}

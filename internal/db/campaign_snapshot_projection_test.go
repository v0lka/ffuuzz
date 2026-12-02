package db

import (
	"context"
	"slices"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

// Production SQL preserves ordered selections, empty selections and current edits.
func TestLiveCampaignSnapshotProjection(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	store := NewCampaignStore(d.DB, zerolog.Nop())
	id := uuid.NewString()
	seeds := []string{uuid.NewString(), uuid.NewString()}
	slices.Sort(seeds)
	var created time.Time
	if err := d.DB.GetContext(ctx, &created, "SELECT COALESCE(MAX(created_at),now()) + INTERVAL '1 day' FROM campaigns"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.DB.Exec("DELETE FROM campaigns WHERE id=$1", id)
		_, _ = d.DB.Exec("DELETE FROM recordings WHERE id=ANY($1)", pq.Array(seeds))
	})
	for _, seed := range seeds {
		if _, err := d.DB.ExecContext(ctx, `INSERT INTO recordings(id,schema_version,created_at,target_scheme,target_host,target_port,target_path)
 VALUES($1,1,now(),'http','projection.invalid',80,$2)`, seed, "/"+seed); err != nil {
			t.Fatal(err)
		}
	}
	campaign := model.Campaign{ID: id, Name: "projection", Status: model.CampaignCreated,
		CreatedAt: created, UpdatedAt: created, RecordingIDs: []string{seeds[1], seeds[0]},
		Config: model.CampaignConfig{Limits: model.CampaignLimits{RPS: 111}}}
	if err := store.Create(ctx, campaign); err != nil {
		t.Fatal(err)
	}
	for _, empty := range []bool{false, true} {
		want := seeds
		if empty {
			campaign.RecordingIDs = []string{}
			campaign.Config.Limits.RPS = 222
			want = []string{}
			if err := store.Update(ctx, id, time.Now(), model.CampaignEdit{RecordingIDs: &campaign.RecordingIDs, Config: &campaign.Config}); err != nil {
				t.Fatal(err)
			}
		}
		observed, err := store.GetByID(ctx, id)
		if err != nil || observed == nil || observed.Config.Limits.RPS != campaign.Config.Limits.RPS || observed.RecordingIDs == nil || !slices.Equal(observed.RecordingIDs, want) {
			t.Fatal("detail projection lost configuration or recording links", observed, err)
		}
		for _, status := range []string{"", "CREATED"} {
			page, err := store.List(ctx, status, 1, 0)
			if err != nil || len(page) != 1 || page[0].ID != id || page[0].Config.Limits.RPS != campaign.Config.Limits.RPS || page[0].RecordingIDs == nil || !slices.Equal(page[0].RecordingIDs, want) {
				t.Fatal("page projection lost configuration or recording links", page, err)
			}
		}
	}
}

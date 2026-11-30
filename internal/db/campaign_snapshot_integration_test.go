package db

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

// Block a real reader after it takes its statement snapshot, commit an edit,
// then verify that settings and recording links still belong to one version.
func TestLiveCampaignReadsUseOneSnapshotDuringEdit(t *testing.T) {
	d := performanceDatabase(t)
	for _, mode := range []string{"detail", "list", "filtered-list"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			store := NewCampaignStore(d.DB, zerolog.Nop())
			id, oldSeed, newSeed := uuid.NewString(), uuid.NewString(), uuid.NewString()
			for _, seed := range []string{oldSeed, newSeed} {
				if _, err := d.DB.ExecContext(ctx, `INSERT INTO recordings(id,schema_version,created_at,target_scheme,target_host,target_port,target_path)
 VALUES($1,1,now(),'http','snapshot.invalid',80,$2)`, seed, "/"+seed); err != nil {
					t.Fatal(err)
				}
			}
			before := model.Campaign{ID: id, Name: "before", Status: model.CampaignCreated,
				CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(), RecordingIDs: []string{oldSeed},
				Config: model.CampaignConfig{Limits: model.CampaignLimits{RPS: 111}}}
			if err := store.Create(ctx, before); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_, _ = d.DB.Exec("DELETE FROM campaigns WHERE id=$1", id)
				_, _ = d.DB.Exec("DELETE FROM recordings WHERE id=ANY($1)", pq.Array([]string{oldSeed, newSeed}))
			})

			// A private view pauses only this reader; the normal writer uses public tables.
			schema := pq.QuoteIdentifier("snapshot_" + strings.ReplaceAll(uuid.NewString(), "-", ""))
			lockID := uuid.New()
			lockKey := int64(binary.BigEndian.Uint64(lockID[:8]) >> 1)
			if _, err := d.DB.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = d.DB.Exec("DROP SCHEMA " + schema + " CASCADE") })
			if _, err := d.DB.ExecContext(ctx, fmt.Sprintf(`CREATE FUNCTION %s.read_gate() RETURNS boolean
 LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_advisory_xact_lock(%d); RETURN TRUE; END $$;
 CREATE VIEW %s.campaigns AS SELECT c.* FROM public.campaigns c
 WHERE c.id=%s::uuid AND %s.read_gate()`, schema, lockKey, schema, pq.QuoteLiteral(id), schema)); err != nil {
				t.Fatal(err)
			}
			readerDB, err := sqlx.Open("postgres", os.Getenv("FFUUZZ_FIX_TEST_DSN"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = readerDB.Close() }()
			readerDB.SetMaxOpenConns(1)
			if _, err := readerDB.ExecContext(ctx, "SET search_path TO "+schema+",public"); err != nil {
				t.Fatal(err)
			}
			var readerPID int
			if err := readerDB.GetContext(ctx, &readerPID, "SELECT pg_backend_pid()"); err != nil {
				t.Fatal(err)
			}
			blocker, err := d.DB.Connx(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = blocker.Close() }()
			if _, err := blocker.ExecContext(ctx, "SELECT pg_advisory_lock($1)", lockKey); err != nil {
				t.Fatal(err)
			}
			locked := true
			defer func() {
				if !locked {
					return
				}
				unlock, stop := context.WithTimeout(context.Background(), time.Second)
				defer stop()
				_, _ = blocker.ExecContext(unlock, "SELECT pg_advisory_unlock($1)", lockKey)
			}()

			// The buffered result lets failure cleanup release a paused reader safely.
			type outcome struct {
				campaign *model.Campaign
				err      error
			}
			result := make(chan outcome, 1)
			reader := NewCampaignStore(readerDB, zerolog.Nop())
			load := func() (*model.Campaign, error) {
				if mode == "detail" {
					return reader.GetByID(ctx, id)
				}
				status := ""
				if mode == "filtered-list" {
					status = "CREATED"
				}
				rows, err := reader.List(ctx, status, 50, 0)
				if err != nil {
					return nil, err
				}
				if len(rows) != 1 {
					return nil, fmt.Errorf("expected one campaign, got %d", len(rows))
				}
				return &rows[0], nil
			}
			go func() { campaign, err := load(); result <- outcome{campaign, err} }()
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for {
				var waiting bool
				if err := d.DB.GetContext(ctx, &waiting, `SELECT EXISTS(SELECT 1 FROM pg_locks
 WHERE pid=$1 AND locktype='advisory' AND NOT granted)`, readerPID); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatal("reader never reached the snapshot barrier", ctx.Err())
				case <-ticker.C:
				}
			}

			// Commit both changes while the reader still holds its earlier snapshot.
			after := before
			after.Name, after.Config.Limits.RPS = "after", 222
			after.RecordingIDs = []string{newSeed}
			if err := store.Update(ctx, after.ID, after.UpdatedAt, model.CampaignEdit{Name: &after.Name, RecordingIDs: &after.RecordingIDs, Config: &after.Config}); err != nil {
				t.Fatal(err)
			}
			if _, err := blocker.ExecContext(ctx, "SELECT pg_advisory_unlock($1)", lockKey); err != nil {
				t.Fatal(err)
			}
			locked = false
			select {
			case observed := <-result:
				if observed.err != nil || observed.campaign == nil {
					t.Fatal("snapshot read failed", observed.err)
				}
				if observed.campaign.Name != "before" || observed.campaign.Config.Limits.RPS != 111 || !slices.Equal(observed.campaign.RecordingIDs, []string{oldSeed}) {
					t.Fatal("read mixed committed campaign versions", observed.campaign)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			fresh, err := load()
			if err != nil || fresh == nil || fresh.Name != "after" || fresh.Config.Limits.RPS != 222 || !slices.Equal(fresh.RecordingIDs, []string{newSeed}) {
				t.Fatal("a new read did not observe the committed edit", fresh, err)
			}
		})
	}
}

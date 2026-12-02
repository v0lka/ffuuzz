package db

import (
	"context"
	"errors"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"
	"os"
	"testing"
	"time"
)

// A real lifecycle UPDATE owns the quota/campaign locks before the edit starts.
// The edit must wait, reread the committed status, and leave both fields and
// recording links untouched. Checking PostgreSQL's lock wait avoids a sleep race.
func TestLiveCampaignEditDuringLifecycleTransition(t *testing.T) {
	d := performanceDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, status := range []model.CampaignStatus{model.CampaignStarting, model.CampaignStopping} {
		for _, add := range []bool{false, true} {
			t.Run(string(status)+map[bool]string{true: "/add", false: "/edit"}[add], func(t *testing.T) {
				id, recording := uuid.NewString(), uuid.NewString()
				host := id + ".edit.invalid"
				if _, err := d.DB.ExecContext(ctx, "INSERT INTO campaigns(id,name,status) VALUES($1,'original','CREATED')", id); err != nil {
					t.Fatal(err)
				}
				if _, err := d.DB.ExecContext(ctx, "INSERT INTO recordings(id,schema_version,created_at,target_scheme,target_host,target_port,target_path,entry_count) VALUES($1,1,now(),'http',$2,80,'/a_%',0)", recording, host); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					_, _ = d.DB.Exec("DELETE FROM campaigns WHERE id=$1", id)
					_, _ = d.DB.Exec("DELETE FROM recordings WHERE id=$1", recording)
				})
				writer, err := sqlx.Open("postgres", os.Getenv("FFUUZZ_FIX_TEST_DSN"))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = writer.Close() }()
				writer.SetMaxOpenConns(1)
				var pid int
				if err := writer.GetContext(ctx, &pid, "SELECT pg_backend_pid()"); err != nil {
					t.Fatal(err)
				}
				tx, err := d.DB.BeginTxx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback() }()
				if _, err := tx.ExecContext(ctx, "UPDATE campaigns SET status=$1 WHERE id=$2", status, id); err != nil {
					t.Fatal(err)
				}
				store := NewCampaignStore(writer, zerolog.Nop())
				result := make(chan error, 1)
				go func() {
					if add {
						_, err := store.AddRecordingsByFilter(ctx, id, "http", host, 80, `/a_%`)
						result <- err
					} else {
						name, seeds := "changed", []string{recording}
						result <- store.Update(ctx, id, time.Now(), model.CampaignEdit{Name: &name, RecordingIDs: &seeds})
					}
				}()
				ticker := time.NewTicker(5 * time.Millisecond)
				defer ticker.Stop()
				for {
					var waiting bool
					if err := d.DB.GetContext(ctx, &waiting, "SELECT COALESCE(wait_event_type='Lock',false) FROM pg_stat_activity WHERE pid=$1", pid); err != nil {
						t.Fatal(err)
					}
					if waiting {
						break
					}
					select {
					case err := <-result:
						t.Fatalf("write escaped uncommitted lifecycle transition: %v", err)
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					case <-ticker.C:
					}
				}
				if err := tx.Commit(); err != nil {
					t.Fatal(err)
				}
				select {
				case err := <-result:
					if !errors.Is(err, model.ErrCampaignNotEditable) {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				campaign, err := NewCampaignStore(d.DB, zerolog.Nop()).GetByID(ctx, id)
				if err != nil || campaign.Name != "original" || campaign.Status != status || len(campaign.RecordingIDs) != 0 {
					t.Fatalf("campaign changed: %+v error=%v", campaign, err)
				}
			})
		}
	}
}

func TestLiveCampaignEditableWritesPreserveFiltersAndLinks(t *testing.T) {
	d := performanceDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	store := NewCampaignStore(d.DB, zerolog.Nop())
	host := uuid.NewString() + ".filter-edit.invalid"
	matching, other := uuid.NewString(), uuid.NewString()
	for id, path := range map[string]string{matching: "/a_%/one", other: "/abX/two"} {
		if _, err := d.DB.ExecContext(ctx, "INSERT INTO recordings(id,schema_version,created_at,target_scheme,target_host,target_port,target_path,entry_count) VALUES($1,1,now(),'http',$2,80,$3,0)", id, host, path); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = d.DB.Exec("DELETE FROM recordings WHERE target_host=$1", host) })
	for _, status := range []model.CampaignStatus{model.CampaignCreated, model.CampaignStopped, model.CampaignFinished, model.CampaignFailed} {
		t.Run(string(status), func(t *testing.T) {
			c := model.Campaign{ID: uuid.NewString(), Name: "original", Status: model.CampaignCreated, CreatedAt: time.Now(), UpdatedAt: time.Now()}
			n, err := store.CreateWithFilter(ctx, c, "http", host, 80, `/a_%`)
			if err != nil || n != 1 {
				t.Fatalf("literal filter: added=%d error=%v", n, err)
			}
			t.Cleanup(func() { _, _ = d.DB.Exec("DELETE FROM campaigns WHERE id=$1", c.ID) })
			saved, err := store.GetByID(ctx, c.ID)
			if err != nil || len(saved.RecordingIDs) != 1 || saved.RecordingIDs[0] != matching {
				t.Fatalf("filter mismatch: %+v %v", saved, err)
			}
			if _, err := d.DB.ExecContext(ctx, "UPDATE campaigns SET status=$1 WHERE id=$2", status, c.ID); err != nil {
				t.Fatal(err)
			}
			for attempt, want := range []int{1, 0} {
				n, err := store.AddRecordingsByFilter(ctx, c.ID, "http", host, 80, "")
				if err != nil || n != want {
					t.Fatalf("add attempt=%d count=%d error=%v", attempt, n, err)
				}
			}
			c.Name = "changed"
			c.RecordingIDs = []string{other}
			c.Config.Target.BaseURL = "https://[::1]:8443"
			if err := store.Update(ctx, c.ID, time.Now(), model.CampaignEdit{Name: &c.Name, RecordingIDs: &c.RecordingIDs, Config: &c.Config}); err != nil {
				t.Fatal(err)
			}
			saved, err = store.GetByID(ctx, c.ID)
			if err != nil || saved.Name != "changed" || saved.Status != status || saved.Config.Target.BaseURL != c.Config.Target.BaseURL || len(saved.RecordingIDs) != 1 || saved.RecordingIDs[0] != other {
				t.Fatalf("edit mismatch: %+v %v", saved, err)
			}
		})
	}
	empty := model.Campaign{ID: uuid.NewString(), Name: "empty", Status: model.CampaignCreated, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if _, err := store.CreateWithFilter(ctx, empty, "http", host+".missing", 80, ""); err == nil {
		t.Fatal("empty filter accepted")
	}
	saved, err := store.GetByID(ctx, empty.ID)
	if err != nil || saved != nil {
		t.Fatalf("empty creation was not rolled back: %+v %v", saved, err)
	}
}

func TestLiveCampaignConfigRevisionRejectsConcurrentStaleWrite(t *testing.T) {
	d := performanceDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	store := NewCampaignStore(d.DB, zerolog.Nop())
	c := model.Campaign{ID: uuid.NewString(), Name: "original", Status: model.CampaignCreated, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	c.Config.Limits.MaxTests = 1000
	if err := store.Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec("DELETE FROM campaigns WHERE id=$1", c.ID) })
	revision, err := c.Config.Revision()
	if err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		name  string
		limit int
		err   error
	}
	start, results := make(chan struct{}), make(chan outcome, 2)
	for name, limit := range map[string]int{"first": 500, "second": 250} {
		go func() {
			<-start
			config := c.Config
			config.Limits.MaxTests = limit
			err := store.Update(ctx, c.ID, time.Now(), model.CampaignEdit{Name: &name, Config: &config, ExpectedConfigRevision: &revision})
			results <- outcome{name, limit, err}
		}()
	}
	close(start)
	winner, loser := <-results, <-results
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || !errors.Is(loser.err, model.ErrCampaignConfigChanged) {
		t.Fatalf("winner=%+v loser=%+v", winner, loser)
	}
	saved, err := store.GetByID(ctx, c.ID)
	if err != nil || saved == nil || saved.Name != winner.name || saved.Config.Limits.MaxTests != winner.limit {
		t.Fatalf("saved=%+v error=%v, want winning edit %+v", saved, err, winner)
	}
}

func TestLiveCampaignRecordingEditChecksRevisionAndCanShrinkAboveQuota(t *testing.T) {
	d := performanceDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	store := NewCampaignStore(d.DB, zerolog.Nop())
	first, second := uuid.NewString(), uuid.NewString()
	host := uuid.NewString() + ".recording-edit.invalid"
	for id, path := range map[string]string{first: "/first", second: "/second"} {
		if _, err := d.DB.ExecContext(ctx, `INSERT INTO recordings(id,schema_version,created_at,target_scheme,target_host,target_port,target_path)
 VALUES($1,1,now(),'http',$2,80,$3)`, id, host, path); err != nil {
			t.Fatal(err)
		}
	}
	c := model.Campaign{ID: uuid.NewString(), Name: "original", Status: model.CampaignCreated, CreatedAt: time.Now(), UpdatedAt: time.Now(), RecordingIDs: []string{first}}
	if err := store.Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.DB.Exec("DELETE FROM campaigns WHERE id=$1", c.ID)
		_, _ = d.DB.Exec("DELETE FROM recordings WHERE target_host=$1", host)
	})
	stale := model.CampaignRecordingRevision(c.RecordingIDs)
	if n, err := store.AddRecordingsByFilter(ctx, c.ID, "http", host, 80, "/second"); n != 1 || err != nil {
		t.Fatalf("add recording: %d %v", n, err)
	}
	name, empty := "stale edit", []string{}
	if err := store.Update(ctx, c.ID, time.Now(), model.CampaignEdit{Name: &name, RecordingIDs: &empty, ExpectedRecordingRevision: &stale}); !errors.Is(err, model.ErrCampaignRecordingsChanged) {
		t.Fatalf("stale draft: %v", err)
	}
	saved, err := store.GetByID(ctx, c.ID)
	if err != nil || saved == nil || len(saved.RecordingIDs) != 2 || saved.Name != c.Name {
		t.Fatalf("stale write changed campaign: %+v %v", saved, err)
	}

	// Reduce the quota enough that reinserting even the retained link would fail.
	var oldLimit int64
	if err := d.DB.GetContext(ctx, &oldLimit, "SELECT max_rows FROM storage_budget WHERE id"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, "UPDATE storage_budget SET max_rows=used_rows-2 WHERE id"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec("UPDATE storage_budget SET max_rows=$1 WHERE id", oldLimit) })
	current := model.CampaignRecordingRevision([]string{saved.RecordingIDs[1], saved.RecordingIDs[0]})
	if err := store.Update(ctx, c.ID, time.Now(), model.CampaignEdit{RecordingIDs: &c.RecordingIDs, ExpectedRecordingRevision: &current}); err != nil {
		t.Fatalf("shrink selection: %v", err)
	}
	saved, err = store.GetByID(ctx, c.ID)
	if err != nil || saved == nil || len(saved.RecordingIDs) != 1 || saved.RecordingIDs[0] != first {
		t.Fatalf("shrunken selection: %+v %v", saved, err)
	}
	if err := store.Update(ctx, c.ID, time.Now(), model.CampaignEdit{RecordingIDs: &empty, ExpectedRecordingRevision: &stale}); err != nil {
		t.Fatalf("clear selection: %v", err)
	}
	saved, err = store.GetByID(ctx, c.ID)
	if err != nil || saved == nil || len(saved.RecordingIDs) != 0 {
		t.Fatalf("empty selection: %+v %v", saved, err)
	}
}

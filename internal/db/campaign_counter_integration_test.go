package db

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"
)

// Historical fixtures isolate migration state, campaign history and quota caps.
func campaignCounterFixture(t *testing.T) (string, *Database, *CampaignStore, model.Campaign) {
	t.Helper()
	dsn := migrationFixture(t, 46)
	raw, err := sqlx.Connect("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	d := &Database{DB: raw}
	store := NewCampaignStore(raw, zerolog.Nop())
	c := model.Campaign{ID: uuid.NewString(), Name: "lifetime counter upgrade", Status: model.CampaignCreated, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(), Config: model.CampaignConfig{Limits: model.CampaignLimits{Workers: 1, MaxTests: 10_000_000, ReqTimeoutMs: 1000}}}
	if err := store.Create(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	return dsn, d, store, c
}

func beginCounterRun(t *testing.T, store *CampaignStore, campaignID string) model.CampaignRun {
	t.Helper()
	ctx := context.Background()
	c, err := store.GetByID(ctx, campaignID)
	if err != nil {
		t.Fatal(err)
	}
	run := model.CampaignRun{ID: uuid.NewString(), CampaignID: campaignID, CreatedAt: time.Now().UTC(), Seed: 17, ConfigVersion: model.CampaignRunConfigVersion, AlgorithmVersion: model.CampaignRunAlgorithmVersion, Config: c.Config}
	if err := store.BeginRun(ctx, c, run); err != nil {
		t.Fatal(err)
	}
	return run
}

// Comparing the whole budget row also catches accidental changes to control reserves.
func counterBudget(t *testing.T, d *Database) string {
	t.Helper()
	var snapshot string
	if err := d.DB.Get(&snapshot, `SELECT jsonb_build_object('data',to_jsonb(b),
 'control',(SELECT to_jsonb(c) FROM control_budget c WHERE id))::text FROM storage_budget b WHERE id`); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func assertCounterReads(t *testing.T, store *CampaignStore, campaignID string, total, baseline int64) {
	t.Helper()
	ctx := context.Background()
	c, err := store.GetByID(ctx, campaignID)
	if err != nil || c == nil || c.TestsDone != total || c.RunTestsStart != baseline || c.Progress == nil || c.Progress.TestsDone != total {
		t.Fatal("campaign read lost lifetime counters", c, err)
	}
	page, err := store.List(ctx, "", 50, 0)
	if err != nil || len(page) != 1 || page[0].TestsDone != total || page[0].RunTestsStart != baseline || page[0].Progress.TestsDone != total {
		t.Fatal("campaign list lost lifetime counters", page, err)
	}
	report, err := store.CampaignReportSnapshot(ctx, campaignID)
	if err != nil || report == nil || report.Campaign.TestsDone != total {
		t.Fatal("report lost lifetime counter", report, err)
	}
	data, err := json.Marshal(report.Campaign)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	var number int64
	if err := json.Unmarshal(wire["tests_done"], &number); err != nil || number != total {
		t.Fatal("report counter changed its numeric JSON format", string(data), err)
	}
}

func TestLiveCampaignLifetimeCounterUpgradeAndRuns(t *testing.T) {
	dsn, d, store, c := campaignCounterFixture(t)
	ctx := context.Background()
	const intMax int64 = 1<<31 - 1
	if _, err := d.DB.Exec(`UPDATE campaigns SET tests_done=$1 WHERE id=$2`, intMax-1, c.ID); err != nil {
		t.Fatal(err)
	}
	legacy := beginCounterRun(t, store, c.ID)
	fillCompletionQuota(t, d)
	if err := store.IncrementTests(ctx, c.ID, 1); err != nil {
		t.Fatal(err)
	}
	// The old schema fails on the second test of a fresh run, then still finalizes.
	assertCrawlUpgradeSQLState(t, store.IncrementTests(ctx, c.ID, 1), "22003")
	assertCounterReads(t, store, c.ID, intMax, intMax-1)
	saved, err := store.GetRun(ctx, c.ID, legacy.ID)
	if err != nil || saved == nil || saved.TestsDone != 1 {
		t.Fatal("old overflow was not atomic", saved, err)
	}
	if err := store.CompleteRun(ctx, legacy.ID, model.CampaignFailed, model.ExecutionStats{}, "COUNTER_CAPACITY"); err != nil {
		t.Fatal("old overflow prevented finalization", err)
	}
	legacySnapshot, err := store.GetRun(ctx, c.ID, legacy.ID)
	if err != nil {
		t.Fatal(err)
	}
	legacyJSON, err := json.Marshal(legacySnapshot)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("v46 reproduced SQLSTATE 22003 at lifetime INT_MAX with one current-run test; finalization succeeded")

	// Admit the next run before filling capacity again; counters need no evidence bytes.
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=used_bytes+1048576,max_rows=used_rows+100 WHERE id`); err != nil {
		t.Fatal(err)
	}
	first := beginCounterRun(t, store, c.ID)
	fillCompletionQuota(t, d)
	budget := counterBudget(t, d)
	upgraded, err := Open(dsn, zerolog.Nop())
	if err != nil {
		t.Fatal("full quota blocked lifetime counter upgrade", err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	if got := counterBudget(t, d); got != budget {
		t.Fatal("migration changed quota usage or limits", got, budget)
	}
	assertCounterReads(t, store, c.ID, intMax, intMax)
	if err := store.IncrementTests(ctx, c.ID, 1); err != nil {
		t.Fatal("upgraded counter rejected INT boundary crossing", err)
	}
	assertCounterReads(t, store, c.ID, intMax+1, intMax)
	for range 2 {
		if err := store.CompleteRun(ctx, first.ID, model.CampaignFinished, model.ExecutionStats{}, "COMPLETED"); err != nil {
			t.Fatal(err)
		}
	}
	if got := counterBudget(t, d); got != budget {
		t.Fatal("operational counters changed quota", got, budget)
	}
	_, err = d.DB.Exec(`UPDATE campaigns SET name=name || 'x' WHERE id=$1`, c.ID)
	assertCrawlUpgradeSQLState(t, err, "53100")
	assertBatchQuota(t, d)

	// A later run captures the BIGINT total and projects only its own small delta.
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=used_bytes+1048576,max_rows=used_rows+100 WHERE id`); err != nil {
		t.Fatal(err)
	}
	second := beginCounterRun(t, store, c.ID)
	assertCounterReads(t, store, c.ID, intMax+1, intMax+1)
	if ok, err := store.UpdateStatus(ctx, c.ID, model.CampaignStarting, model.CampaignRunning); err != nil || !ok {
		t.Fatal("running transition lost the BIGINT snapshot", ok, err)
	}
	if err := store.IncrementTests(ctx, c.ID, 7); err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteRun(ctx, second.ID, model.CampaignFinished, model.ExecutionStats{}, "COMPLETED"); err != nil {
		t.Fatal(err)
	}
	assertCounterReads(t, store, c.ID, intMax+8, intMax+1)
	for id, want := range map[string]int{legacy.ID: 1, first.ID: 1, second.ID: 7} {
		run, err := store.GetRun(ctx, c.ID, id)
		if err != nil || run == nil || run.TestsDone != want {
			t.Fatal("run projection changed history", run, want, err)
		}
	}
	old, err := store.GetRun(ctx, c.ID, legacy.ID)
	if err != nil {
		t.Fatal(err)
	}
	oldJSON, err := json.Marshal(old)
	if err != nil || string(oldJSON) != string(legacyJSON) {
		t.Fatal("migration or later runs rewrote history", string(oldJSON), string(legacyJSON), err)
	}
	if _, err := d.DB.Exec(`UPDATE campaigns SET name=name || 'x' WHERE id=$1`, c.ID); err != nil {
		t.Fatal("ordinary growth failed with available quota", err)
	}
	assertBatchQuota(t, d)
}

func TestLiveCampaignLifetimeCounterProjectionRollback(t *testing.T) {
	dsn, d, store, c := campaignCounterFixture(t)
	upgraded, err := Open(dsn, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	const total int64 = 1<<31 + 17
	if _, err := d.DB.Exec(`UPDATE campaigns SET tests_done=$1 WHERE id=$2`, total, c.ID); err != nil {
		t.Fatal(err)
	}
	run := beginCounterRun(t, store, c.ID)
	// Inject a projection fault without changing the production per-run contract.
	if _, err := d.DB.Exec(`CREATE FUNCTION reject_counter_projection() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected counter projection fault'; END $$;
 CREATE TRIGGER reject_counter_projection BEFORE UPDATE OF tests_done ON campaign_runs FOR EACH ROW EXECUTE FUNCTION reject_counter_projection()`); err != nil {
		t.Fatal(err)
	}
	before, err := store.GetByID(context.Background(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	budget := counterBudget(t, d)
	assertCrawlUpgradeSQLState(t, store.IncrementTests(context.Background(), c.ID, 1), "P0001")
	after, err := store.GetByID(context.Background(), c.ID)
	if err != nil || after.TestsDone != before.TestsDone || after.RunTestsStart != before.RunTestsStart || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatal("failed projection committed a partial campaign update", after, before, err)
	}
	saved, err := store.GetRun(context.Background(), c.ID, run.ID)
	if err != nil || saved == nil || saved.TestsDone != 0 || counterBudget(t, d) != budget {
		t.Fatal("failed projection changed run or quota", saved, err)
	}
	assertBatchQuota(t, d)
}

func TestLiveCampaignLifetimeCounterMigrationRoundTrip(t *testing.T) {
	for _, test := range []struct {
		name  string
		total int64
	}{{"representable", 1<<31 - 1}, {"out of INTEGER range", 1<<31 + 17}} {
		t.Run(test.name, func(t *testing.T) {
			dsn, d, _, c := campaignCounterFixture(t)
			source, err := iofs.New(migrationsFS, "migrations")
			if err != nil {
				t.Fatal(err)
			}
			runner, err := migrate.NewWithSourceInstance("iofs", source, dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = runner.Close() })
			var originalTrigger string
			if err := d.DB.Get(&originalTrigger, `SELECT pg_get_triggerdef(oid) FROM pg_trigger WHERE tgrelid='campaigns'::regclass AND tgname='campaign_run_projection'`); err != nil {
				t.Fatal(err)
			}
			if err := runner.Migrate(47); err != nil {
				t.Fatal(err)
			}
			if _, err := d.DB.Exec(`UPDATE campaigns SET tests_done=$1,run_tests_start=$1 WHERE id=$2`, test.total, c.ID); err != nil {
				t.Fatal(err)
			}
			fillCompletionQuota(t, d)
			budget := counterBudget(t, d)
			err = runner.Migrate(46)
			wantType, wantVersion, wantDirty := "integer", uint(46), false
			if test.total > 1<<31-1 {
				// A real failed downgrade rolls back DDL and leaves the migration ledger dirty.
				if err == nil {
					t.Fatal("downgrade truncated an out-of-range total")
				}
				wantType, wantDirty = "bigint", true
			} else if err != nil {
				t.Fatal(err)
			}
			var version uint
			var dirty bool
			err = d.DB.QueryRow(`SELECT version,dirty FROM schema_migrations`).Scan(&version, &dirty)
			if err != nil || version != wantVersion || dirty != wantDirty {
				t.Fatal("unexpected downgrade ledger", version, dirty, err)
			}
			var columnType, nullable, columnDefault string
			if err := d.DB.QueryRow(`SELECT data_type,is_nullable,column_default FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='campaigns' AND column_name='tests_done'`).Scan(&columnType, &nullable, &columnDefault); err != nil || columnType != wantType || nullable != "NO" || columnDefault != "0" {
				t.Fatal("migration lost the column contract", columnType, nullable, columnDefault, err)
			}
			var trigger string
			if err := d.DB.Get(&trigger, `SELECT pg_get_triggerdef(oid) FROM pg_trigger WHERE tgrelid='campaigns'::regclass AND tgname='campaign_run_projection'`); err != nil || trigger != originalTrigger {
				t.Fatal("migration lost the projection trigger", trigger, originalTrigger, err)
			}
			var total, baseline int64
			if err := d.DB.QueryRow(`SELECT tests_done,run_tests_start FROM campaigns WHERE id=$1`, c.ID).Scan(&total, &baseline); err != nil || total != test.total || baseline != test.total || counterBudget(t, d) != budget {
				t.Fatal("downgrade changed data or quota", total, baseline, err)
			}
			assertBatchQuota(t, d)
			if !wantDirty {
				if err := runner.Migrate(47); err != nil {
					t.Fatal("re-upgrade failed", err)
				}
				if counterBudget(t, d) != budget {
					t.Fatal("re-upgrade changed quota")
				}
			}
		})
	}
}

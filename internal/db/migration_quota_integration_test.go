package db

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

type crawlQuotaUpgradeFixture struct {
	database                            *Database
	dsn, jobID, recordingID, campaignID string
	bytes, rows, maxBytes               int64
}

func newCrawlQuotaUpgradeFixture(t *testing.T, headroom int64) crawlQuotaUpgradeFixture {
	t.Helper()
	f := crawlQuotaUpgradeFixture{dsn: migrationFixture(t, 42), jobID: uuid.NewString(), recordingID: uuid.NewString(), campaignID: uuid.NewString()}
	raw, err := sqlx.Connect("postgres", f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	f.database = &Database{DB: raw}
	if _, err := raw.Exec(`INSERT INTO crawl_jobs(id,status,created_at,updated_at,snapshot)
 VALUES($1,'FINISHED',now(),now(),jsonb_build_object('recording_ids',jsonb_build_array($2::text)))`, f.jobID, f.recordingID); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO campaigns(id,name) VALUES($1,'upgrade quota')`, f.campaignID); err != nil {
		t.Fatal(err)
	}
	store := NewRecordingStore(raw, zerolog.Nop())
	for _, source := range []string{"crawl", "proxy"} {
		id := f.recordingID
		if source != "crawl" {
			id = uuid.NewString()
		}
		seed := model.RecordingSession{ID: id, SchemaVersion: 1, Source: source, Kind: model.RecordingScenario, CreatedAt: time.Now(), Target: model.TargetInfo{Scheme: "https", Host: source + ".upgrade.test", Port: 443, Path: "/"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now(), Request: model.RequestData{Method: "GET", Path: "/"}}}}
		if _, err := store.Upsert(context.Background(), seed); err != nil {
			t.Fatal(err)
		}
	}
	assertBatchQuota(t, f.database)
	if err := raw.QueryRow(`UPDATE storage_budget SET max_bytes=used_bytes+$1,max_rows=used_rows WHERE id
 RETURNING used_bytes,used_rows,max_bytes`, headroom).Scan(&f.bytes, &f.rows, &f.maxBytes); err != nil {
		t.Fatal(err)
	}
	return f
}

func assertCrawlUpgradeSQLState(t *testing.T, err error, code string) {
	t.Helper()
	var cause *pq.Error
	if !errors.As(err, &cause) || string(cause.Code) != code {
		t.Fatalf("SQLSTATE = %v, want %s", err, code)
	}
}

func (f crawlQuotaUpgradeFixture) assertUpgraded(t *testing.T) {
	t.Helper()
	var bytes, maxBytes, rows, maxRows int64
	if err := f.database.DB.QueryRow(`SELECT used_bytes,max_bytes,used_rows,max_rows FROM storage_budget WHERE id`).Scan(&bytes, &maxBytes, &rows, &maxRows); err != nil {
		t.Fatal(err)
	}
	if maxBytes != f.maxBytes || maxRows != f.rows || rows != f.rows || bytes <= maxBytes {
		t.Fatal("upgrade changed limits or lost schema accounting", bytes, maxBytes, rows, maxRows)
	}
	var jobID string
	if err := f.database.DB.Get(&jobID, `SELECT crawl_job_id FROM recordings WHERE id=$1`, f.recordingID); err != nil || jobID != f.jobID {
		t.Fatal("backfill lost provenance", jobID, err)
	}
	assertBatchQuota(t, f.database)
	_, err := f.database.DB.Exec(`UPDATE campaigns SET name=name || 'x' WHERE id=$1`, f.campaignID)
	assertCrawlUpgradeSQLState(t, err, "53100")
	if _, err := f.database.DB.Exec(`UPDATE campaigns SET tests_done=tests_done+1 WHERE id=$1`, f.campaignID); err != nil {
		t.Fatal("quota blocked an operational update", err)
	}
	assertBatchQuota(t, f.database)
}

func TestLiveCrawlProvenanceStartupAtFullQuota(t *testing.T) {
	for _, test := range []struct {
		name     string
		headroom int64
	}{{"full", 0}, {"insufficient headroom", 1}} {
		t.Run(test.name, func(t *testing.T) {
			f := newCrawlQuotaUpgradeFixture(t, test.headroom)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			runtime, err := OpenRuntimeContext(ctx, f.dsn, zerolog.Nop())
			if err != nil {
				t.Fatal("full quota prevented startup", err)
			}
			defer func() { _ = runtime.Close() }()
			var version int
			var dirty bool
			if err := runtime.DB.QueryRow(`SELECT version,dirty FROM schema_migrations`).Scan(&version, &dirty); err != nil || version != 51 || dirty {
				t.Fatal("upgrade left a dirty migration", version, dirty, err)
			}
			f.database = runtime
			f.assertUpgraded(t)
			// Runtime configuration can admit new data after schema accounting finishes.
			limits := model.DefaultStorageLimits()
			limits.DatabaseBytes, limits.DatabaseRows = f.bytes+1<<20, f.rows
			if err := runtime.ConfigureStorage(ctx, limits); err != nil {
				t.Fatal(err)
			}
			if _, err := runtime.DB.Exec(`UPDATE campaigns SET name=name || 'x' WHERE id=$1`, f.campaignID); err != nil {
				t.Fatal("configured capacity was not available", err)
			}
			assertBatchQuota(t, runtime)
		})
	}
}

func TestLiveCrawlProvenanceMigrationHeadroomIsPrivate(t *testing.T) {
	for _, finish := range []string{"commit", "rollback"} {
		t.Run(finish, func(t *testing.T) {
			f := newCrawlQuotaUpgradeFixture(t, 0)
			source, err := migrationsFS.ReadFile("migrations/043_crawl_provenance.up.sql")
			if err != nil {
				t.Fatal(err)
			}
			const backfill = "UPDATE recordings r SET crawl_job_id=j.id FROM crawl_jobs j"
			before, after, found := strings.Cut(string(source), backfill)
			if !found {
				t.Fatal("backfill statement missing")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			migration, err := f.database.DB.Connx(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				cleanup, stop := context.WithTimeout(context.Background(), time.Second)
				defer stop()
				_, _ = migration.ExecContext(cleanup, "ROLLBACK")
				_ = migration.Close()
			}()
			if _, err := migration.ExecContext(ctx, before); err != nil {
				t.Fatal(err)
			}
			// An independent snapshot must never observe the migration's temporary cap.
			var visible int64
			if err := f.database.DB.GetContext(ctx, &visible, `SELECT max_bytes FROM storage_budget WHERE id`); err != nil || visible != f.maxBytes {
				t.Fatal("migration headroom became visible", visible, err)
			}
			writer, err := f.database.DB.BeginTxx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writer.Rollback() }()
			if _, err := writer.ExecContext(ctx, "SET LOCAL lock_timeout='100ms'"); err != nil {
				t.Fatal(err)
			}
			_, err = writer.ExecContext(ctx, `UPDATE campaigns SET name=name || 'x' WHERE id=$1`, f.campaignID)
			assertCrawlUpgradeSQLState(t, err, "55P03")
			if err := writer.Rollback(); err != nil {
				t.Fatal(err)
			}
			if finish == "commit" {
				if _, err := migration.ExecContext(ctx, backfill+after); err != nil {
					t.Fatal(err)
				}
				f.assertUpgraded(t)
				return
			}
			// A failure after reserving headroom rolls back the schema and limits together.
			_, err = migration.ExecContext(ctx, "SELECT 1/0")
			assertCrawlUpgradeSQLState(t, err, "22012")
			if _, err := migration.ExecContext(ctx, "ROLLBACK"); err != nil {
				t.Fatal(err)
			}
			var bytes, maxBytes int64
			var columnExists bool
			if err := f.database.DB.QueryRow(`SELECT used_bytes,max_bytes FROM storage_budget WHERE id`).Scan(&bytes, &maxBytes); err != nil || bytes != f.bytes || maxBytes != f.maxBytes {
				t.Fatal("rollback leaked schema accounting or headroom", bytes, maxBytes, err)
			}
			if err := f.database.DB.Get(&columnExists, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='recordings' AND column_name='crawl_job_id')`); err != nil || columnExists {
				t.Fatal("failed migration retained its column", columnExists, err)
			}
			assertBatchQuota(t, f.database)
		})
	}
}

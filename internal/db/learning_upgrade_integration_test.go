package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"
)

// Each historical upgrade has isolated tables, quota counters and migration state.
func legacyLearningFixture(t *testing.T, version uint, descriptionBytes int) (string, *sqlx.DB, string, string, []byte) {
	t.Helper()
	dsn := migrationFixture(t, version)
	raw, err := sqlx.Connect("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	campaign, finding := uuid.NewString(), uuid.NewString()
	analysis, err := json.Marshal(map[string]string{"description": strings.Repeat("x", descriptionBytes), "classification": "retained", "model_used": "local/legacy"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO campaigns(id,name) VALUES($1,'legacy learning upgrade')`, campaign); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO findings(id,campaign_id,type,signature,method,endpoint,llm_analysis)
 VALUES($1,$2,'SERVER_ERROR','legacy-upgrade','GET','/',$3::jsonb)`, finding, campaign, string(analysis)); err != nil {
		t.Fatal(err)
	}
	return dsn, raw, campaign, finding, analysis
}

func TestLiveLearningMigrationPreservesFullQuota(t *testing.T) {
	for _, bound := range []string{"rows", "bytes"} {
		t.Run(bound, func(t *testing.T) {
			dsn, raw, campaign, finding, original := legacyLearningFixture(t, 21, 64)
			query := `UPDATE storage_budget SET max_rows=used_rows WHERE id`
			if bound == "bytes" {
				query = `UPDATE storage_budget SET max_bytes=used_bytes WHERE id`
			}
			if _, err := raw.Exec(query); err != nil {
				t.Fatal(err)
			}
			var maxBytes, maxRows int64
			if err := raw.QueryRow(`SELECT max_bytes,max_rows FROM storage_budget WHERE id`).Scan(&maxBytes, &maxRows); err != nil {
				t.Fatal(err)
			}
			src, err := iofs.New(migrationsFS, "migrations")
			if err != nil {
				t.Fatal(err)
			}
			upgrade, err := migrate.NewWithSourceInstance("iofs", src, dsn)
			if err != nil {
				t.Fatal(err)
			}
			err = upgrade.Migrate(22)
			_, _ = upgrade.Close()
			if err != nil {
				t.Fatal("retaining historical evidence failed at full quota", err)
			}
			var version int
			var dirty bool
			if err := raw.QueryRow(`SELECT version,dirty FROM schema_migrations`).Scan(&version, &dirty); err != nil || version != 22 || dirty {
				t.Fatal("upgrade changed migration state incorrectly", version, dirty, err)
			}
			var capsUnchanged, resultRetained bool
			if err := raw.Get(&capsUnchanged, `SELECT max_bytes=$1 AND max_rows=$2 FROM storage_budget WHERE id`, maxBytes, maxRows); err != nil || !capsUnchanged {
				t.Fatal("migration changed configured caps", err)
			}
			if err := raw.Get(&resultRetained, `SELECT f.llm_analysis=$2::jsonb AND h.data->'analysis'=$2::jsonb
 AND h.data->>'id'=h.id::text AND h.data->>'prompt_version'='legacy/unknown'
 FROM findings f JOIN finding_analysis_runs h ON h.finding_id=f.id WHERE f.id=$1`, finding, string(original)); err != nil || !resultRetained {
				t.Fatal("migration changed or omitted old evidence", err)
			}
			assertBatchQuota(t, &Database{DB: raw})
			_, err = raw.Exec(`INSERT INTO campaigns(id,name) VALUES($1,'must still respect quota')`, uuid.NewString())
			assertCrawlUpgradeSQLState(t, err, "53100")
			if _, err := raw.Exec(`UPDATE campaigns SET status='RUNNING' WHERE id=$1`, campaign); err != nil {
				t.Fatal("migration blocked an operational state change", err)
			}
		})
	}
}

// Other sessions observe the configured caps and cannot spend temporary migration capacity.
func TestLiveLearningMigrationHeadroomRemainsPrivate(t *testing.T) {
	for _, finish := range []string{"commit", "rollback"} {
		t.Run(finish, func(t *testing.T) {
			_, raw, campaign, _, _ := legacyLearningFixture(t, 21, 64)
			var maxBytes, maxRows int64
			if err := raw.QueryRow(`UPDATE storage_budget SET max_bytes=used_bytes,max_rows=used_rows WHERE id
 RETURNING max_bytes,max_rows`).Scan(&maxBytes, &maxRows); err != nil {
				t.Fatal(err)
			}
			source, err := migrationsFS.ReadFile("migrations/022_learning_history.up.sql")
			if err != nil {
				t.Fatal(err)
			}
			const insert = "INSERT INTO finding_analysis_runs"
			before, after, found := strings.Cut(string(source), insert)
			if !found {
				t.Fatal("backfill statement missing")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			migration, err := raw.Connx(ctx)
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
			var originalCaps bool
			if err := raw.GetContext(ctx, &originalCaps, `SELECT max_bytes=$1 AND max_rows=$2 FROM storage_budget WHERE id`, maxBytes, maxRows); err != nil || !originalCaps {
				t.Fatal("another session observed private capacity", err)
			}
			writer, err := raw.Connx(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writer.Close() }()
			if _, err := writer.ExecContext(ctx, "SET lock_timeout='50ms'"); err != nil {
				t.Fatal(err)
			}
			_, err = writer.ExecContext(ctx, `UPDATE campaigns SET status='RUNNING' WHERE id=$1`, campaign)
			assertCrawlUpgradeSQLState(t, err, "55P03")
			if finish == "commit" {
				_, err = migration.ExecContext(ctx, insert+after)
			} else {
				_, err = migration.ExecContext(ctx, "ROLLBACK")
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := raw.GetContext(ctx, &originalCaps, `SELECT max_bytes=$1 AND max_rows=$2 FROM storage_budget WHERE id`, maxBytes, maxRows); err != nil || !originalCaps {
				t.Fatal("migration finish changed caps", err)
			}
			assertBatchQuota(t, &Database{DB: raw})
		})
	}
}

func TestLiveLearningPreflightKeepsOversizedLegacyDataClean(t *testing.T) {
	for _, test := range []struct {
		version uint
		bytes   int
	}{{7, 600 << 10}, {21, 600 << 10}, {21, (512 << 10) - 256}} {
		t.Run(fmt.Sprintf("v%d/%d", test.version, test.bytes), func(t *testing.T) {
			dsn, raw, _, finding, original := legacyLearningFixture(t, test.version, test.bytes)
			for range 2 {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				runtime, err := OpenRuntimeContext(ctx, dsn, zerolog.Nop())
				cancel()
				if runtime != nil || !errors.Is(err, ErrLegacyAnalysisTooLarge) {
					t.Fatal("oversized evidence did not fail before migration", err)
				}
				var unchanged, dirty bool
				var actualVersion uint
				if err := raw.QueryRow(`SELECT version,dirty FROM schema_migrations`).Scan(&actualVersion, &dirty); err != nil || actualVersion != test.version || dirty {
					t.Fatal("preflight left a dirty or changed schema", actualVersion, dirty, err)
				}
				if err := raw.Get(&unchanged, `SELECT llm_analysis=$2::jsonb FROM findings WHERE id=$1`, finding, string(original)); err != nil || !unchanged {
					t.Fatal("preflight changed old evidence", err)
				}
			}
			// An explicit user-side correction can be retried without repairing schema_migrations.
			if _, err := raw.Exec(`UPDATE findings SET llm_analysis='{"classification":"retained"}'::jsonb WHERE id=$1`, finding); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			runtime, err := OpenRuntimeContext(ctx, dsn, zerolog.Nop())
			if err != nil {
				t.Fatal("prepared legacy evidence could not be upgraded", err)
			}
			defer func() { _ = runtime.Close() }()
			assertBatchQuota(t, runtime)
		})
	}
}

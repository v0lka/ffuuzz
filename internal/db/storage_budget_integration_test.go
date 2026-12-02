package db

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

// Match migration 017 on small isolated tables without changing runtime limits.
func installStatementQuota(tb testing.TB, database *sqlx.DB, table string) {
	tb.Helper()
	name := pq.QuoteIdentifier(table)
	_, err := database.Exec(`CREATE TRIGGER storage_budget_lock BEFORE INSERT OR UPDATE OR DELETE ON ` + name + ` FOR EACH STATEMENT EXECUTE FUNCTION public.ffuuzz_storage_lock();
CREATE TRIGGER storage_budget_insert AFTER INSERT ON ` + name + ` REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION public.ffuuzz_storage_guard_statement();
CREATE TRIGGER storage_budget_update AFTER UPDATE ON ` + name + ` REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION public.ffuuzz_storage_guard_statement();
CREATE TRIGGER storage_budget_delete AFTER DELETE ON ` + name + ` REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION public.ffuuzz_storage_guard_statement()`)
	if err != nil {
		tb.Fatal(err)
	}
}

// A separate search path gives each test its own globally shared budget row.
func statementQuotaDatabase(tb testing.TB) *sqlx.DB {
	tb.Helper()
	d := performanceDatabase(tb)
	schema := "statement_quota_" + uuid.NewString()[:8]
	if _, err := d.DB.Exec(`CREATE SCHEMA ` + pq.QuoteIdentifier(schema)); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _, _ = d.DB.Exec(`DROP SCHEMA ` + pq.QuoteIdentifier(schema) + ` CASCADE`) })
	u, err := url.Parse(os.Getenv("FFUUZZ_FIX_TEST_DSN"))
	if err != nil {
		tb.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema+",public")
	u.RawQuery = q.Encode()
	database, err := sqlx.Connect("postgres", u.String())
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = database.Close() })
	_, err = database.Exec(`CREATE TABLE storage_budget(LIKE public.storage_budget INCLUDING ALL);
INSERT INTO storage_budget(id) VALUES(TRUE);
CREATE TABLE control_budget(LIKE public.control_budget INCLUDING ALL);
INSERT INTO control_budget(id) VALUES(TRUE);
CREATE TABLE quota_parent(id INTEGER PRIMARY KEY,payload TEXT NOT NULL,status TEXT NOT NULL DEFAULT 'RUNNING');
CREATE TABLE quota_child(id INTEGER PRIMARY KEY,parent_id INTEGER REFERENCES quota_parent(id) ON DELETE CASCADE,payload TEXT NOT NULL)`)
	if err != nil {
		tb.Fatal(err)
	}
	installStatementQuota(tb, database, "quota_parent")
	installStatementQuota(tb, database, "quota_child")
	return database
}

// Independently recompute retained bytes; do not reuse trigger delta formulas.
func assertStatementUsage(t *testing.T, database *sqlx.DB) {
	t.Helper()
	var stored, actual struct {
		Bytes int64 `db:"bytes"`
		Rows  int64 `db:"rows"`
	}
	if err := database.Get(&stored, `SELECT used_bytes AS bytes,used_rows AS rows FROM storage_budget`); err != nil {
		t.Fatal(err)
	}
	if err := database.Get(&actual, `SELECT COALESCE(SUM(public.ffuuzz_payload_size(value)),0) AS bytes,COUNT(*) AS rows
FROM (SELECT to_jsonb(p) AS value FROM quota_parent p UNION ALL SELECT to_jsonb(c) FROM quota_child c) all_rows`); err != nil {
		t.Fatal(err)
	}
	if stored != actual {
		t.Fatalf("quota drift: stored=%+v actual=%+v", stored, actual)
	}
}

func TestLiveStatementQuotaTransitions(t *testing.T) {
	database := statementQuotaDatabase(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
		assertStatementUsage(t, database)
	}
	// Audit quota tuple rewrites, including the zero-delta fast path.
	exec(`CREATE TABLE quota_updates(n INTEGER);
CREATE FUNCTION audit_quota() RETURNS TRIGGER LANGUAGE plpgsql AS $$ BEGIN INSERT INTO quota_updates VALUES(1); RETURN NEW; END $$;
CREATE TRIGGER audit_quota AFTER UPDATE ON storage_budget FOR EACH ROW EXECUTE FUNCTION audit_quota()`)
	exec(`INSERT INTO quota_parent SELECT n,repeat('x',256),'RUNNING' FROM generate_series(1,512) n`)
	var updates int
	if err := database.Get(&updates, `SELECT COUNT(*) FROM quota_updates`); err != nil || updates != 1 {
		t.Fatal("bulk insert must update the budget once", updates, err)
	}
	exec(`UPDATE quota_parent SET status='STOPPED'`)
	exec(`UPDATE quota_parent SET payload='ignored' WHERE FALSE`)
	exec(`DELETE FROM quota_parent WHERE FALSE`)
	exec(`INSERT INTO quota_parent SELECT 1,'ignored','STOPPED' WHERE FALSE`)
	if err := database.Get(&updates, `SELECT COUNT(*) FROM quota_updates`); err != nil || updates != 1 {
		t.Fatal("zero deltas rewrote quota", updates, err)
	}

	// Exercise both UPSERT event relations, conflicts with no change and net updates.
	exec(`INSERT INTO quota_parent VALUES(1,'updated','RUNNING'),(513,'new','RUNNING') ON CONFLICT(id) DO UPDATE SET payload=EXCLUDED.payload`)
	exec(`INSERT INTO quota_parent VALUES(1,'ignored','RUNNING') ON CONFLICT(id) DO NOTHING`)
	exec(`INSERT INTO quota_parent VALUES(1,'ignored','RUNNING') ON CONFLICT(id) DO UPDATE SET payload=EXCLUDED.payload WHERE FALSE`)
	exec(`UPDATE quota_parent SET payload=CASE WHEN id%2=0 THEN repeat('y',1000) ELSE 'small' END`)

	// COPY uses the same aggregate guard and remains transactionally atomic.
	tx, err := database.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`COPY "quota_child" ("id", "parent_id", "payload") FROM STDIN`)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 32 {
		if _, err := stmt.Exec(i, i+1, "copy payload"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := stmt.Exec(); err != nil {
		t.Fatal(err)
	}
	if err := stmt.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	assertStatementUsage(t, database)
	exec(`DELETE FROM quota_parent WHERE id<=16`)
	exec(`WITH parent AS (INSERT INTO quota_parent VALUES(600,'parent','RUNNING') RETURNING id)
INSERT INTO quota_child SELECT 600,id,'child' FROM parent`)

	// A later failure rolls back earlier statement deltas and cascading changes.
	failed, err := database.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := failed.Exec(`DELETE FROM quota_parent`); err != nil {
		t.Fatal(err)
	}
	if err := failed.Rollback(); err != nil {
		t.Fatal(err)
	}
	assertStatementUsage(t, database)
	exec(`UPDATE storage_budget SET max_bytes=used_bytes,max_rows=used_rows`)
	for _, query := range []string{
		`INSERT INTO quota_parent SELECT n,'over capacity','RUNNING' FROM generate_series(700,800) n`,
		`UPDATE quota_parent SET payload=repeat('x',10000)`,
		`INSERT INTO quota_parent VALUES(1,'over capacity','RUNNING') ON CONFLICT(id) DO UPDATE SET payload=EXCLUDED.payload`,
	} {
		_, err := database.Exec(query)
		var pg *pq.Error
		if !errors.As(err, &pg) || pg.Code != "53100" {
			t.Fatal("expected atomic quota rejection", err)
		}
		assertStatementUsage(t, database)
	}
	exec(`UPDATE quota_parent SET status='FINISHED'`)
	exec(`DELETE FROM quota_parent`)
	var count int
	if err := database.Get(&count, `SELECT COUNT(*) FROM quota_child`); err != nil || count != 0 {
		t.Fatal("cascade did not release children", count, err)
	}
}

func TestLiveStatementQuotaConcurrentBatchesAndCancellation(t *testing.T) {
	database := statementQuotaDatabase(t)
	if _, err := database.Exec(`UPDATE storage_budget SET max_rows=12`); err != nil {
		t.Fatal(err)
	}
	// Competing three-row statements share one budget across different tables.
	var accepted atomic.Int64
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			table := "quota_parent"
			if i%2 == 0 {
				table = "quota_child"
			}
			_, err := database.Exec(`INSERT INTO `+table+`(id,payload) SELECT n,'batch' FROM generate_series($1::int,$1::int+2) n`, i*3)
			if err == nil {
				accepted.Add(1)
				return
			}
			var pg *pq.Error
			if !errors.As(err, &pg) || pg.Code != "53100" {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if accepted.Load() != 4 {
		t.Fatal("partially accepted or overcommitted batches", accepted.Load())
	}
	assertStatementUsage(t, database)

	// Cancelling a writer blocked on the shared budget must leave no delta.
	locked, err := database.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locked.Rollback() }()
	if _, err := locked.Exec(`SELECT id FROM storage_budget FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Millisecond)
	defer cancel()
	if _, err := database.ExecContext(ctx, `DELETE FROM quota_child`); err == nil || ctx.Err() == nil {
		t.Fatal("blocked cancellation was ignored", err)
	}
	if err := locked.Rollback(); err != nil {
		t.Fatal(err)
	}
	assertStatementUsage(t, database)
}

func TestLiveStatementQuotaMigrationRoundTrip(t *testing.T) {
	database := statementQuotaDatabase(t)
	// Start with all nine production table shapes and their legacy row guards.
	_, err := database.Exec(`DO $$ DECLARE tbl TEXT; BEGIN
FOREACH tbl IN ARRAY ARRAY['recordings','exchanges','campaigns','campaign_recordings','findings','artifacts','baseline_snapshots','crawl_jobs','operation_requests'] LOOP
EXECUTE format('CREATE TABLE %I(LIKE public.%I INCLUDING ALL)',tbl,tbl);
EXECUTE format('CREATE TRIGGER storage_budget_lock BEFORE INSERT OR UPDATE OR DELETE ON %I FOR EACH STATEMENT EXECUTE FUNCTION public.ffuuzz_storage_lock()',tbl);
EXECUTE format('CREATE TRIGGER storage_budget_guard AFTER INSERT OR UPDATE OR DELETE ON %I FOR EACH ROW EXECUTE FUNCTION public.ffuuzz_storage_guard()',tbl);
END LOOP; END $$;
INSERT INTO campaigns(id,name) VALUES(gen_random_uuid(),'migration fixture');
INSERT INTO findings(campaign_id,type,signature,method,endpoint,details) SELECT id,'TIMEOUT','fixture','POST','/migration','{"preserve":"evidence"}' FROM campaigns;
INSERT INTO artifacts(finding_id,file_path,state) SELECT id,'fixture.json','PENDING' FROM findings`)
	if err != nil {
		t.Fatal(err)
	}
	var before string
	const snapshot = `SELECT jsonb_build_object('budget',(SELECT to_jsonb(b) FROM storage_budget b),'findings',(SELECT jsonb_agg(f) FROM findings f),'artifacts',(SELECT jsonb_agg(a) FROM artifacts a))::text`
	if err := database.Get(&before, snapshot); err != nil {
		t.Fatal(err)
	}
	// Run embedded migration sources, including their real transaction boundaries.
	for _, file := range []string{"017_storage_budget_statements.up.sql", "017_storage_budget_statements.down.sql", "017_storage_budget_statements.up.sql"} {
		source, err := migrationsFS.ReadFile("migrations/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.Exec(string(source)); err != nil {
			t.Fatal(file, err)
		}
		var after string
		if err := database.Get(&after, snapshot); err != nil || before != after {
			t.Fatal("migration changed data or counters", file, err)
		}
		var count int
		pattern, want := "storage_budget_%", 36
		if file == "017_storage_budget_statements.down.sql" {
			want = 18
		}
		err = database.Get(&count, `SELECT COUNT(*) FROM pg_trigger t JOIN pg_class c ON c.oid=t.tgrelid JOIN pg_namespace n ON n.oid=c.relnamespace
WHERE n.nspname=current_schema() AND c.relname=ANY($1::text[]) AND t.tgname LIKE $2`, pq.Array([]string{"recordings", "exchanges", "campaigns", "campaign_recordings", "findings", "artifacts", "baseline_snapshots", "crawl_jobs", "operation_requests"}), pattern)
		if err != nil || count != want {
			t.Fatal("incomplete quota trigger migration", file, count, want, err)
		}
	}
}

// Compare unchanged durable store calls across both quota implementations.
// The embedded upgrade is restored even when the benchmark fails.
func BenchmarkQuotaAccounting(b *testing.B) {
	d := performanceDatabase(b)
	store := d.NewFindingStore(zerolog.Nop())
	up, err := migrationsFS.ReadFile("migrations/017_storage_budget_statements.up.sql")
	if err != nil {
		b.Fatal(err)
	}
	down, err := migrationsFS.ReadFile("migrations/017_storage_budget_statements.down.sql")
	if err != nil {
		b.Fatal(err)
	}
	for _, mode := range []string{"row", "statement"} {
		source := down
		if mode == "statement" {
			source = up
		}
		if _, err := d.DB.Exec(string(source)); err != nil {
			b.Fatal(err)
		}
		if mode == "row" {
			b.Cleanup(func() {
				var exists bool
				if err := d.DB.Get(&exists, `SELECT to_regprocedure('public.ffuuzz_storage_guard_statement()') IS NOT NULL`); err == nil && !exists {
					_, _ = d.DB.Exec(string(up))
				}
			})
		}
		for _, stage := range []string{"create_with_pending", "operational_update"} {
			b.Run(mode+"/"+stage, func(b *testing.B) {
				findings, artifacts := batchFindingFixture(b, d, 1)
				f, a := findings[0], artifacts[0]
				if err := store.CreateWithArtifact(context.Background(), f, a); err != nil {
					b.Fatal(err)
				}
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					var err error
					if stage == "create_with_pending" {
						f.ID, a.ID, f.Signature = uuid.NewString(), uuid.NewString(), fmt.Sprint(i+1)
						err = store.CreateWithArtifact(context.Background(), f, a)
					} else {
						err = claimFixtureReproduction(context.Background(), store, f.ID)
					}
					if err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func TestLiveStorageBudgetProductionReconciliation(t *testing.T) {
	d := performanceDatabase(t)
	// Discover quota-managed tables so new run/history tables cannot be omitted.
	assertBatchQuota(t, d)
}

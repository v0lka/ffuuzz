package db

import (
	"strings"
	"testing"

	"github.com/jmoiron/sqlx"
)

// Both migration directions preserve retained history, strict counters and control capacity.
func TestLiveMaintenanceIndexesMigrationRoundTrip(t *testing.T) {
	pool, err := sqlx.Connect("postgres", migrationFixture(t, 36))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Close() }()
	d := &Database{DB: pool}
	seedCompactionHistory(t, d, 3)
	const snapshot = `SELECT jsonb_build_object(
 'budget',(SELECT to_jsonb(b) FROM storage_budget b),
 'control',(SELECT to_jsonb(b) FROM control_budget b),
 'baselines',(SELECT jsonb_agg(b ORDER BY campaign_id,request_key) FROM baseline_snapshots b),
 'crawls',(SELECT jsonb_agg(c ORDER BY id) FROM crawl_jobs c),
 'operations',(SELECT jsonb_agg(o ORDER BY id) FROM operation_requests o))::text`
	var before string
	if err := pool.Get(&before, snapshot); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"037_maintenance_indexes.up.sql", "037_maintenance_indexes.down.sql", "037_maintenance_indexes.up.sql"} {
		source, err := migrationsFS.ReadFile("migrations/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(string(source)); err != nil {
			t.Fatal(file, err)
		}
		var after string
		if err := pool.Get(&after, snapshot); err != nil || before != after {
			t.Fatal("index migration changed retained data or capacity", file, err)
		}
		want, count := 3, 0
		if strings.HasSuffix(file, ".down.sql") {
			want = 0
		}
		if err := pool.Get(&count, `SELECT count(*) FROM pg_indexes WHERE schemaname=current_schema()
 AND indexname IN ('baseline_snapshots_expiration','crawl_jobs_compaction','operation_requests_compaction')`); err != nil || count != want {
			t.Fatal("index migration was incomplete", file, count, err)
		}
		assertBatchQuota(t, d)
	}
}

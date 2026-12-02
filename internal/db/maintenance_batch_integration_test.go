package db

import (
	"context"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"
)

func maintenanceFixture(t *testing.T) *Database {
	t.Helper()
	pool, err := sqlx.Connect("postgres", migrationFixture(t, 37))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	return &Database{DB: pool}
}

func seedCompactionHistory(t *testing.T, d *Database, count int) string {
	t.Helper()
	id := uuid.NewString()
	for _, query := range []string{
		`INSERT INTO campaigns(id,name) VALUES($1,'maintenance fixture')`,
		`INSERT INTO baseline_snapshots(campaign_id,request_key,measured_at,measured_at_ns,expires_at,snapshot)
 SELECT $1,lpad(to_hex(n),64,'0'),'1999-01-01',0,'1999-01-02','{}' FROM generate_series(1,$2) n`,
		`INSERT INTO crawl_jobs SELECT gen_random_uuid(),'FINISHED','1999-01-01','1999-01-01','{}' FROM generate_series(1,$2)`,
		`INSERT INTO operation_requests(id,kind,key_hash,fingerprint,status,result,created_at,updated_at)
 SELECT gen_random_uuid(),CASE WHEN n%2=0 THEN 'stop_campaign' ELSE 'import' END,$1::text||n::text,'retained-fingerprint','COMPLETED','{"preview":"synthetic"}','1999-01-01','1999-01-01' FROM generate_series(1,$2) n`,
	} {
		args := []any{id, count}
		if !strings.Contains(query, "$1") {
			// PostgreSQL still numbers the sole generate_series argument as $2.
			query = strings.ReplaceAll(query, "$2", "$1")
			args = []any{count}
		} else if !strings.Contains(query, "$2") {
			args = []any{id}
		}
		if _, err := d.DB.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

// Check committed batch sizes, not timing or the implementation's chosen loop count.
func installCompactionAudit(t *testing.T, d *Database, failAfterFirst bool) {
	t.Helper()
	failure := ""
	if failAfterFirst {
		failure = `IF EXISTS(SELECT 1 FROM maintenance_audit) THEN RAISE EXCEPTION 'injected maintenance failure'; END IF;`
	}
	_, err := d.DB.Exec(`CREATE TABLE IF NOT EXISTS maintenance_audit(phase TEXT,n BIGINT,tx BIGINT);
CREATE OR REPLACE FUNCTION audit_maintenance_batch() RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE n BIGINT; BEGIN
 SELECT count(*) INTO n FROM changed;
 IF n=0 THEN RETURN NULL; END IF;
 IF n>128 THEN RAISE EXCEPTION 'oversized metadata batch'; END IF;
 ` + failure + `
 INSERT INTO maintenance_audit VALUES(TG_TABLE_NAME,n,txid_current()); RETURN NULL;
END $$`)
	if err != nil {
		t.Fatal(err)
	}
}

func attachCompactionAudit(t *testing.T, d *Database) {
	t.Helper()
	for _, table := range []string{"baseline_snapshots", "crawl_jobs", "operation_requests"} {
		event, transition := "DELETE", "OLD"
		if table == "operation_requests" {
			event, transition = "UPDATE", "NEW"
		}
		if _, err := d.DB.Exec(`CREATE TRIGGER zz_audit_batch AFTER ` + event + ` ON ` + table + ` REFERENCING ` + transition + ` TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION audit_maintenance_batch()`); err != nil {
			t.Fatal(err)
		}
	}
}

// Compaction releases its budgets between batches and preserves active work and idempotency.
func TestLiveMetadataCompactionBatchesAndRetainedKeys(t *testing.T) {
	d := maintenanceFixture(t)
	id := seedCompactionHistory(t, d, 300)
	installCompactionAudit(t, d, false)
	attachCompactionAudit(t, d)
	for _, query := range []string{
		`INSERT INTO crawl_jobs VALUES(gen_random_uuid(),'RUNNING','1999-01-01','1999-01-01','{}'),(gen_random_uuid(),'FINISHED','2001-01-01','2001-01-01','{}')`,
		`INSERT INTO operation_requests(id,kind,key_hash,fingerprint,status,result,created_at,updated_at) VALUES(gen_random_uuid(),'start_campaign','active','active','RUNNING','{"preview":"active"}','1999-01-01','1999-01-01'),(gen_random_uuid(),'start_campaign','recent','recent','COMPLETED','{"preview":"recent"}','2001-01-01','2001-01-01')`,
	} {
		if _, err := d.DB.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.CompactHistory(context.Background(), time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	var count, transactions int
	if err := d.DB.Get(&transactions, `SELECT count(DISTINCT tx) FROM maintenance_audit`); err != nil || transactions < 9 {
		t.Fatal("batches shared a long transaction", transactions, err)
	}
	for _, check := range []struct {
		query string
		want  int
	}{
		{`SELECT count(*) FROM baseline_snapshots`, 0},
		{`SELECT count(*) FROM crawl_jobs`, 2},
		{`SELECT count(*) FROM operation_requests`, 302},
		{`SELECT count(*) FROM operation_requests WHERE fingerprint='retained-fingerprint' AND status='COMPLETED' AND result='null'::jsonb`, 300},
		{`SELECT count(*) FROM operation_requests WHERE key_hash IN ('active','recent') AND result<>'null'::jsonb`, 2},
	} {
		if err := d.DB.Get(&count, check.query); err != nil || count != check.want {
			t.Fatal("compaction removed protected history", check.query, count, err)
		}
	}
	if err := d.DB.Get(&count, `SELECT count(*) FROM campaigns WHERE id=$1`, id); err != nil || count != 1 {
		t.Fatal("compaction removed campaign", err)
	}
}

// A failed later batch leaves previous commits intact; repeating maintenance completes it.
func TestLiveMetadataCompactionInterruptedProgressCanResume(t *testing.T) {
	d := maintenanceFixture(t)
	seedCompactionHistory(t, d, 300)
	installCompactionAudit(t, d, true)
	attachCompactionAudit(t, d)
	cutoff := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := d.CompactHistory(context.Background(), cutoff); err == nil {
		t.Fatal("injected failure disappeared")
	}
	var remaining int
	if err := d.DB.Get(&remaining, `SELECT count(*) FROM baseline_snapshots`); err != nil || remaining != 172 {
		t.Fatal("successful batch was rolled back or failed batch committed", remaining, err)
	}
	installCompactionAudit(t, d, false)
	if err := d.CompactHistory(context.Background(), cutoff); err != nil {
		t.Fatal(err)
	}
	if err := d.DB.Get(&remaining, `SELECT count(*) FROM baseline_snapshots`); err != nil || remaining != 0 {
		t.Fatal("maintenance could not resume", remaining, err)
	}
}

// Expired data can be reclaimed incrementally without changing usable inputs or run history.
func TestLiveExpiredRunInputCleanupBoundsAndResume(t *testing.T) {
	d := maintenanceFixture(t)
	ctx := context.Background()
	store := NewCampaignStore(d.DB, zerolog.Nop())
	id, expired, usable := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := d.DB.Exec(`INSERT INTO campaigns(id,name) VALUES($1,'expired input fixture');`, id); err != nil {
		t.Fatal(err)
	}
	for _, run := range []string{expired, usable} {
		if _, err := d.DB.Exec(`INSERT INTO campaign_runs(id,campaign_id,status,created_at,seed,config_version,algorithm_version,config,recording_ids) VALUES($1,$2,'FINISHED',now(),1,1,$3,'{}','[]')`, run, id, model.CampaignRunAlgorithmVersion); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.DB.Exec(`INSERT INTO campaign_run_inputs VALUES($1,1,'1999-01-01',$3,'null'),($2,1,now()+interval '1 day',$3,'null');`, expired, usable, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`INSERT INTO campaign_run_input_sessions SELECT $1,n,convert_to(repeat('p',CASE WHEN n=0 THEN 5242880 ELSE 65536 END),'UTF8') FROM generate_series(0,300) n`, expired); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`INSERT INTO campaign_run_input_sessions VALUES($1,0,'usable payload')`, usable); err != nil {
		t.Fatal(err)
	}
	// Inject a failure after one oversized row to prove the first commit is independently durable.
	if _, err := d.DB.Exec(`CREATE TABLE input_cleanup_audit(n BIGINT,bytes BIGINT,tx BIGINT);
CREATE FUNCTION audit_input_cleanup() RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE n BIGINT; b BIGINT; BEGIN
 SELECT count(*),COALESCE(sum(octet_length(payload)),0) INTO n,b FROM removed;
 IF n=0 THEN RETURN NULL; END IF;
 IF n>128 OR (b>4194304 AND n>1) THEN RAISE EXCEPTION 'oversized input cleanup batch'; END IF;
 IF EXISTS(SELECT 1 FROM input_cleanup_audit) AND current_setting('ffuuzz.test_resume',TRUE) IS DISTINCT FROM 'on' THEN RAISE EXCEPTION 'injected cleanup failure'; END IF;
 INSERT INTO input_cleanup_audit VALUES(n,b,txid_current()); RETURN NULL;
END $$;
CREATE TRIGGER zz_audit_input_cleanup AFTER DELETE ON campaign_run_input_sessions REFERENCING OLD TABLE AS removed FOR EACH STATEMENT EXECUTE FUNCTION audit_input_cleanup()`); err != nil {
		t.Fatal(err)
	}
	if err := store.PurgeExpiredRunInputs(ctx); err == nil {
		t.Fatal("injected cleanup error disappeared")
	}
	var count int
	if err := d.DB.Get(&count, `SELECT count(*) FROM campaign_run_input_sessions WHERE run_id=$1`, expired); err != nil || count != 300 {
		t.Fatal("failed cleanup lost its committed progress", count, err)
	}
	if _, err := d.DB.Exec(`DROP TRIGGER zz_audit_input_cleanup ON campaign_run_input_sessions; DROP FUNCTION audit_input_cleanup()`); err != nil {
		t.Fatal(err)
	}
	// Audit all remaining batches without further failure injection.
	if _, err := d.DB.Exec(`CREATE FUNCTION audit_input_cleanup() RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE n BIGINT; b BIGINT; BEGIN
 SELECT count(*),COALESCE(sum(octet_length(payload)),0) INTO n,b FROM removed;
 IF n>128 OR (b>4194304 AND n>1) THEN RAISE EXCEPTION 'oversized input cleanup batch'; END IF;
 IF n>0 THEN INSERT INTO input_cleanup_audit VALUES(n,b,txid_current()); END IF;
 RETURN NULL; END $$;
CREATE TRIGGER zz_audit_input_cleanup AFTER DELETE ON campaign_run_input_sessions REFERENCING OLD TABLE AS removed FOR EACH STATEMENT EXECUTE FUNCTION audit_input_cleanup()`); err != nil {
		t.Fatal(err)
	}
	if err := store.PurgeExpiredRunInputs(ctx); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		query string
		want  int
	}{
		{`SELECT count(*) FROM campaign_run_inputs`, 1},
		{`SELECT count(*) FROM campaign_run_input_sessions`, 1},
		{`SELECT count(*) FROM campaign_runs`, 2},
		{`SELECT count(DISTINCT tx) FROM input_cleanup_audit`, 6},
	} {
		if err := d.DB.Get(&count, check.query); err != nil || count != check.want {
			t.Fatal("expired cleanup changed unrelated data or exceeded its batch", check.query, count, err)
		}
	}
}

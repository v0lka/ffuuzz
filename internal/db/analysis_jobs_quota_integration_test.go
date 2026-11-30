package db

import (
	"context"
	"encoding/json"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
	"strings"
	"testing"
	"time"
)

// Recompute retained payloads independently, including optional protocol tables.
func assertBatchQuota(t *testing.T, d *Database) {
	t.Helper()
	var stored struct {
		Bytes int64 `db:"used_bytes"`
		Rows  int64 `db:"used_rows"`
	}
	if err := d.DB.Get(&stored, `SELECT
 used_bytes+COALESCE((to_jsonb(b)->>'control_bytes')::bigint,0) AS used_bytes,
 used_rows+COALESCE((to_jsonb(b)->>'control_rows')::bigint,0) AS used_rows
 FROM storage_budget b WHERE id`); err != nil {
		t.Fatal(err)
	}
	// Historical fixtures retain the combined row; current schemas use an independent control row.
	var independent bool
	if err := d.DB.Get(&independent, `SELECT EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relname='control_budget')`); err != nil {
		t.Fatal(err)
	}
	if independent {
		var bytes, rows int64
		if err := d.DB.QueryRow(`SELECT used_bytes,used_rows FROM control_budget WHERE id`).Scan(&bytes, &rows); err != nil {
			t.Fatal(err)
		}
		stored.Bytes += bytes
		stored.Rows += rows
	}
	var tables []string
	if err := d.DB.Select(&tables, `SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relkind IN ('r','p') AND NOT c.relispartition AND EXISTS(SELECT 1 FROM pg_trigger t WHERE t.tgrelid=c.oid AND t.tgname IN ('storage_budget_insert','storage_budget_guard'))`); err != nil {
		t.Fatal(err)
	}
	var actualBytes, actualRows int64
	for _, table := range tables {
		var usage struct {
			Bytes int64 `db:"bytes"`
			Rows  int64 `db:"rows"`
		}
		if err := d.DB.Get(&usage, `SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(t))),0) AS bytes,count(*) AS rows FROM `+pq.QuoteIdentifier(table)+` t`); err != nil {
			t.Fatal(err)
		}
		actualBytes += usage.Bytes
		actualRows += usage.Rows
	}
	// Browser sessions prepay bounded control state without generic data triggers.
	var browserCapture bool
	if err := d.DB.Get(&browserCapture, `SELECT EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relname='browser_capture_sessions')`); err != nil {
		t.Fatal(err)
	}
	if browserCapture {
		var bytes, rows int64
		if err := d.DB.QueryRow(`SELECT COALESCE(SUM(octet_length(config::text)+4608),0),count(*) FROM browser_capture_sessions`).Scan(&bytes, &rows); err != nil {
			t.Fatal(err)
		}
		actualBytes += bytes
		actualRows += rows
	}
	if actualBytes != stored.Bytes || actualRows != stored.Rows {
		t.Fatalf("quota drift: actual=%d/%d stored=%d/%d", actualBytes, actualRows, stored.Bytes, stored.Rows)
	}
}

func TestLiveDurableBatchQuotaReconcileAndMigrationRoundtrip(t *testing.T) {
	// Roll back version 23 only in its historical schema, without later columns
	// or shared functions from other tests that it could silently downgrade.
	raw, err := sqlx.Connect("postgres", migrationFixture(t, 23))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	d, jobs, history, _, cid, ids, _ := batchFixtureWithDatabase(t, 1, &Database{DB: raw})
	ctx := context.Background()
	now := time.Now().UTC()
	assertBatchQuota(t, d)
	j, _, err := jobs.CreateBatch(ctx, model.AnalysisJob{ID: uuid.NewString(), CampaignID: cid, Status: "queued", Mode: "reanalyze", ModelRequested: "fixture", CreatedAt: now, UpdatedAt: now, DeadlineAt: now.Add(time.Minute)}, model.AnalysisBatchInput{FindingIDs: ids}, "quota-reconcile", "args")
	if err != nil {
		t.Fatal(err)
	}
	assertBatchQuota(t, d)
	item, err := jobs.ClaimBatchItem(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertBatchQuota(t, d)
	r := model.AnalysisRun{ID: uuid.NewString(), FindingID: item.FindingID, BatchJobID: j.ID, BatchOrdinal: item.Ordinal, Status: "running", StartedAt: now, Input: json.RawMessage(`{}`)}
	if err := history.BeginAnalysis(ctx, cid, r); err != nil {
		t.Fatal(err)
	}
	assertBatchQuota(t, d)
	r.Status = "succeeded"
	r.CompletedAt = &now
	r.Analysis = &model.LLMAnalysis{Classification: "fixture", Description: strings.Repeat("x", 32<<10)}
	if err := history.FinishAnalysis(ctx, r); err != nil {
		t.Fatal(err)
	}
	assertBatchQuota(t, d)
	for _, name := range []string{"023_analysis_jobs.down.sql", "023_analysis_jobs.up.sql"} {
		data, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = d.DB.Exec(string(data)); err != nil {
			t.Fatal(name, err)
		}
		assertBatchQuota(t, d)
	}
}

package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

func publishedHistory(t *testing.T, d *Database) contract.Write {
	t.Helper()
	ctx := context.Background()
	s := d.NewAutopilotStore()
	w := autopilotCreateWrite(uuid.NewString(), "history-epoch")
	if _, err := s.Save(ctx, w); err != nil {
		t.Fatal(err)
	}
	w = autopilotReportSealWrite(t, w.Document, contract.Usage{})
	if _, err := s.Save(ctx, w); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSnapshot(ctx, autopilotReportSnapshot(w.Document.Task.ID, w.Document.ReportSeal.ReportRef, "task_report", w.Document.ReportSeal.Body), "history-epoch"); err != nil {
		t.Fatal(err)
	}
	w = autopilotNextWrite(t, w.Document, "task_finalized")
	w.Control = true
	w.AllowStopped = true
	w.Document.Task.State = contract.Partial
	w.Document.Task.ReportRef = w.Document.ReportSeal.ReportRef
	if _, err := s.Save(ctx, w); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestLiveAutopilotHistoryFreezePreservesReceiptsAtFullQuota(t *testing.T) {
	d := startReservationDatabase(t, 49)
	ctx := context.Background()
	w := publishedHistory(t, d)
	id := w.Document.Task.ID
	s := d.NewAutopilotStore()
	preview, err := d.FreezeAutopilotHistory(ctx, id, false)
	if err != nil || preview.Frozen || preview.ReleasableBytes < 1<<20 {
		t.Fatal(preview, err)
	}
	before, _ := d.StorageUsage(ctx)
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=used_bytes,max_rows=used_rows`); err != nil {
		t.Fatal(err)
	}
	frozen, err := d.FreezeAutopilotHistory(ctx, id, true)
	if err != nil || !frozen.Frozen || !frozen.Applied || frozen.ReleasedBytes != preview.ReleasableBytes {
		t.Fatal(frozen, err)
	}
	after, _ := d.StorageUsage(ctx)
	if before.Bytes-after.Bytes != frozen.ReleasedBytes || before.Rows != after.Rows {
		t.Fatal("quota drift", before, after, frozen)
	}
	if receipt, err := s.Save(ctx, w); err != nil || receipt != w.Receipt {
		t.Fatal("historical retry lost", receipt, err)
	}
	view, err := s.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	beforeJSON, _ := json.Marshal(w.Document)
	afterJSON, _ := json.Marshal(view.Document)
	if string(beforeJSON) != string(afterJSON) {
		t.Fatal("freezing rewrote historical document")
	}
	late := autopilotNextWrite(t, view.Document, "task_stopped")
	late.Control = true
	late.AllowStopped = true
	if _, err := s.Save(ctx, late); !errors.Is(err, contract.ErrStopped) {
		t.Fatal("late document growth admitted", err)
	}
	if err := s.RequestStop(ctx, id); err != nil {
		t.Fatal("independent Stop failed", err)
	}
	if receipt, err := s.Save(ctx, w); err != nil || receipt != w.Receipt {
		t.Fatal("Stop lost old receipt", err)
	}
	if again, err := d.FreezeAutopilotHistory(ctx, id, true); err != nil || !again.Frozen || again.ReleasedBytes != 0 {
		t.Fatal("freeze retry changed quota", again, err)
	}
	if _, err := d.DB.Exec(`UPDATE autopilot_tasks SET document=document-'history_frozen' WHERE id=$1`, id); err == nil {
		t.Fatal("history reopened")
	}
	// The exact sealed report remains available through the ordinary reader.
	if report, err := s.GetSnapshot(ctx, id, w.Document.ReportSeal.ReportRef); err != nil || string(report.Content) != string(w.Document.ReportSeal.Body) {
		t.Fatal("published report lost", err)
	}
	assertBatchQuota(t, d)
}

func TestLiveAutopilotHistoryMigrationRollback(t *testing.T) {
	d := startReservationDatabase(t, 48)
	ctx := context.Background()
	w := publishedHistory(t, d)
	for _, schema := range []struct {
		version int
		dirty   bool
	}{{48, false}, {49, true}} {
		if _, err := d.DB.Exec(`UPDATE schema_migrations SET version=$1,dirty=$2`, schema.version, schema.dirty); err != nil {
			t.Fatal(err)
		}
		for _, apply := range []bool{false, true} {
			if _, err := d.FreezeAutopilotHistory(ctx, w.Document.Task.ID, apply); !errors.Is(err, ErrTaskHistorySchema) {
				t.Fatal("old or dirty schema accepted maintenance", schema, apply, err)
			}
		}
	}
	if _, err := d.DB.Exec(`UPDATE schema_migrations SET version=48,dirty=FALSE`); err != nil {
		t.Fatal(err)
	}
	before, _ := d.StorageUsage(ctx)
	for _, file := range []string{"049_autopilot_history.up.sql", "049_autopilot_history.down.sql", "049_autopilot_history.up.sql"} {
		script, err := migrationsFS.ReadFile("migrations/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.DB.Exec(string(script)); err != nil {
			t.Fatal(file, err)
		}
		version := 49
		if strings.HasSuffix(file, ".down.sql") {
			version = 48
		}
		if _, err := d.DB.Exec(`UPDATE schema_migrations SET version=$1,dirty=FALSE`, version); err != nil {
			t.Fatal(err)
		}
		after, _ := d.StorageUsage(ctx)
		if after.Bytes != before.Bytes || after.Rows != before.Rows {
			t.Fatal("unfrozen migration changed quota", file, before, after)
		}
	}
	if _, err := d.FreezeAutopilotHistory(ctx, w.Document.Task.ID, true); err != nil {
		t.Fatal(err)
	}
	conn, err := d.DB.Connx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	script, err := migrationsFS.ReadFile("migrations/049_autopilot_history.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, string(script)); err == nil {
		t.Fatal("rollback reopened frozen history")
	}
	if _, err := conn.ExecContext(ctx, `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	var frozen bool
	if err := conn.GetContext(ctx, &frozen, `SELECT document->>'history_frozen'='true' FROM autopilot_tasks WHERE id=$1`, w.Document.Task.ID); err != nil || !frozen {
		t.Fatal("failed downgrade changed history", frozen, err)
	}
}

func TestLiveAutopilotHistoryRejectsUnsettledAndOwned(t *testing.T) {
	d := startReservationDatabase(t, 49)
	ctx := context.Background()
	w := publishedHistory(t, d)
	id := w.Document.Task.ID
	var original []byte
	if err := d.DB.Get(&original, `SELECT document FROM autopilot_tasks WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct{ path, value string }{
		{"{task,state}", `"running"`}, {"{task,report_ref}", `""`},
		{"{actions}", `{"late":{"status":"unknown"}}`}, {"{resources}", `{"late":{"status":"active"}}`},
		{"{planner_turns}", `{"late":{"status":"running"}}`}, {"{fuzzer_steps}", `{"late":{"observation_pending":true}}`},
		{"{delegations}", `{"late":{"status":"completed","cleanup_pending":true}}`},
	} {
		if _, err := d.DB.Exec(`UPDATE autopilot_tasks SET document=jsonb_set($2::jsonb,$3::text[],$4::jsonb) WHERE id=$1`, id, original, change.path, change.value); err != nil {
			t.Fatal(err)
		}
		if _, err := d.FreezeAutopilotHistory(ctx, id, true); !errors.Is(err, ErrTaskHistoryUnsettled) {
			t.Fatal("unsettled history frozen", change.path, err)
		}
	}
	if _, err := d.DB.Exec(`UPDATE autopilot_tasks SET document=$2 WHERE id=$1`, id, original); err != nil {
		t.Fatal(err)
	}
	// Recovery can leave unknown inference even when the task itself is terminal.
	permit := uuid.NewString()
	if _, err := d.DB.Exec(`INSERT INTO autopilot_budget_permits(id,task_id,document) VALUES($1::uuid,$2::uuid,jsonb_build_object('permit',jsonb_build_object('ID',($1::uuid)::text,'TaskID',($2::uuid)::text,'Status','unknown')))`, permit, id); err != nil {
		t.Fatal(err)
	}
	if _, err := d.FreezeAutopilotHistory(ctx, id, true); !errors.Is(err, ErrTaskHistoryUnsettled) {
		t.Fatal("unknown budget permit was ignored", err)
	}
	if _, err := d.DB.Exec(`DELETE FROM autopilot_budget_permits WHERE id=$1`, permit); err != nil {
		t.Fatal(err)
	}
	owner, err := d.DB.Connx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close() }()
	if _, err := owner.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, runtimeOwnershipLock); err != nil {
		t.Fatal(err)
	}
	if _, err := d.FreezeAutopilotHistory(ctx, id, true); !errors.Is(err, ErrRuntimeOwned) {
		t.Fatal("live owner ignored", err)
	}
	if _, err := owner.ExecContext(ctx, `SELECT pg_advisory_unlock($1)`, runtimeOwnershipLock); err != nil {
		t.Fatal(err)
	}
}

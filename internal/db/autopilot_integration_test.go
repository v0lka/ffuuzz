package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/config"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

func autopilotCreateWrite(key, epoch string) contract.Write {
	id := uuid.NewString()
	now := time.Now().UTC()
	r := contract.Receipt{TaskID: id, KeyHash: key, Fingerprint: "create-fingerprint", Kind: "create", EntityID: id, Revision: 1, Seq: 1}
	d := contract.Document{
		Task:  contract.Task{ID: id, Goal: "Inspect the selected local fixture", BackendID: "local", State: contract.Planning, Revision: 1, Epoch: epoch, CreatedAt: now, UpdatedAt: now, Limits: contract.DefaultLimits()},
		Steps: map[string]contract.Step{}, Delegations: map[string]contract.Delegation{}, Actions: map[string]contract.Action{}, Resources: map[string]contract.Resource{},
		Receipts: map[string]contract.Receipt{key: r}, Events: []contract.Event{{Seq: 1, Revision: 1, Kind: "task_created", EntityID: id, At: now}}, LastSeq: 1,
	}
	return contract.Write{Document: d, Receipt: r, Create: true}
}

func autopilotNextWrite(t *testing.T, old contract.Document, kind string) contract.Write {
	t.Helper()
	data, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	var d contract.Document
	if err = json.Unmarshal(data, &d); err != nil {
		t.Fatal(err)
	}
	d.Task.Revision++
	d.Task.UpdatedAt = time.Now().UTC()
	d.LastSeq++
	r := contract.Receipt{TaskID: d.Task.ID, KeyHash: uuid.NewString(), Fingerprint: kind, Kind: kind, EntityID: d.Task.ID, Revision: d.Task.Revision, Seq: d.LastSeq}
	d.Receipts[r.KeyHash] = r
	d.Events = append(d.Events, contract.Event{Seq: d.LastSeq, Revision: d.Task.Revision, Kind: kind, EntityID: d.Task.ID, At: d.Task.UpdatedAt})
	if len(d.Events) > contract.MaxEvents {
		d.Events = d.Events[len(d.Events)-contract.MaxEvents:]
	}
	return contract.Write{Document: d, ExpectedRevision: old.Task.Revision, Receipt: r}
}

func autopilotFixture(t *testing.T) (*Database, *AutopilotStore, contract.Write) {
	t.Helper()
	d := performanceDatabase(t)
	s := NewAutopilotStore(d.DB)
	w := autopilotCreateWrite(uuid.NewString(), uuid.NewString())
	if _, err := s.Save(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM autopilot_tasks WHERE id=$1`, w.Document.Task.ID) })
	return d, s, w
}

func TestAutopilotDocumentBounds(t *testing.T) {
	w := autopilotCreateWrite("key", "epoch")
	if _, err := autopilotDocumentBytes(w); err != nil {
		t.Fatal(err)
	}
	w.Document.Messages = []contract.Message{{Text: strings.Repeat("x", contract.MaxDocumentBytes)}}
	if _, err := autopilotDocumentBytes(w); !errors.Is(err, contract.ErrLimit) {
		t.Fatal("oversized document accepted", err)
	}
}

func TestLiveAutopilotCreateCASAndStop(t *testing.T) {
	d, s, first := autopilotFixture(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			retry := autopilotCreateWrite(first.Receipt.KeyHash, uuid.NewString())
			r, err := s.Save(ctx, retry)
			if err != nil || r != first.Receipt {
				t.Errorf("create retry changed identity: %+v %v", r, err)
			}
		})
	}
	wg.Wait()
	var count int
	if err := d.DB.Get(&count, `SELECT count(*) FROM autopilot_tasks WHERE create_key=$1`, first.Receipt.KeyHash); err != nil || count != 1 {
		t.Fatal("duplicate task admission", count, err)
	}
	conflict := autopilotCreateWrite(first.Receipt.KeyHash, first.Document.Task.Epoch)
	conflict.Receipt.Fingerprint = "changed"
	if _, err := s.Save(ctx, conflict); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("create key changed semantics", err)
	}
	next := autopilotNextWrite(t, first.Document, "plan_accepted")
	next.Document.Task.State = contract.Ready
	if _, err := s.Save(ctx, next); err != nil {
		t.Fatal(err)
	}
	stale := autopilotNextWrite(t, first.Document, "different_plan")
	if _, err := s.Save(ctx, stale); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("stale revision won", err)
	}
	if err := s.RequestStop(ctx, first.Document.Task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(ctx, next); err != nil {
		t.Fatal("original accepted receipt lost after Stop", err)
	}
	late := autopilotNextWrite(t, next.Document, "start")
	late.Document.Task.State = contract.Running
	if _, err := s.Save(ctx, late); !errors.Is(err, contract.ErrStopped) {
		t.Fatal("late Start cleared Stop", err)
	}
	late.AllowStopped = true
	if _, err := s.Save(ctx, late); !errors.Is(err, contract.ErrStopped) {
		t.Fatal("AllowStopped admitted running state", err)
	}
	late.Document.Task.State = contract.Cancelled
	if _, err := s.Save(ctx, late); err != nil {
		t.Fatal(err)
	}
	v, err := s.Get(ctx, first.Document.Task.ID)
	if err != nil || !v.StopRequested || v.Document.Task.State != contract.Cancelled || v.Document.LastSeq != late.Receipt.Seq {
		t.Fatal("inconsistent document and watermark", v, err)
	}
}

func TestLiveAutopilotCompletionReserveAtFullQuota(t *testing.T) {
	d, s, first := autopilotFixture(t)
	ctx := context.Background()
	var maxBytes, maxRows, usedBytes, usedRows int64
	if err := d.DB.QueryRow(`SELECT max_bytes,max_rows,used_bytes,used_rows FROM storage_budget WHERE id`).Scan(&maxBytes, &maxRows, &usedBytes, &usedRows); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.DB.Exec(`UPDATE storage_budget SET max_bytes=$1,max_rows=$2 WHERE id`, maxBytes, maxRows)
	})
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=GREATEST(used_bytes,1),max_rows=GREATEST(used_rows,1) WHERE id`); err != nil {
		t.Fatal(err)
	}
	current := first.Document
	// Cross the 9→10 digit boundary in receipt/revision/sequence counters while
	// adding substantial data. The prepaid canonical document remains constant.
	for range 12 {
		w := autopilotNextWrite(t, current, "message")
		w.Document.Messages = append(w.Document.Messages, contract.Message{ID: uuid.NewString(), Kind: "user", Text: strings.Repeat("m", 8192)})
		if _, err := s.Save(ctx, w); err != nil {
			t.Fatal("prepaid result rejected at retained-data capacity", err)
		}
		current = w.Document
	}
	if err := s.RequestStop(ctx, first.Document.Task.ID); err != nil {
		t.Fatal("Stop required new capacity", err)
	}
	finish := autopilotNextWrite(t, current, "cancelled")
	finish.Document.Task.State, finish.AllowStopped = contract.Cancelled, true
	if _, err := s.Save(ctx, finish); err != nil {
		t.Fatal("terminal fact required new capacity", err)
	}
	var afterBytes, afterRows int64
	if err := d.DB.QueryRow(`SELECT used_bytes,used_rows FROM storage_budget WHERE id`).Scan(&afterBytes, &afterRows); err != nil || afterBytes != usedBytes || afterRows != usedRows {
		t.Fatal("document reserve drift", usedBytes, afterBytes, usedRows, afterRows, err)
	}
}

func autopilotTestSnapshot(task, text string, expires time.Time) contract.Snapshot {
	sum := sha256.Sum256([]byte(text))
	return contract.Snapshot{ID: uuid.NewString(), TaskID: task, Kind: "inputs", SHA256: hex.EncodeToString(sum[:]), Content: []byte(text), Available: true, ExpiresAt: expires}
}

func TestLiveAutopilotSnapshotIdentityCapacityAndExpiry(t *testing.T) {
	_, s, first := autopilotFixture(t)
	ctx := context.Background()
	epoch := first.Document.Task.Epoch
	in := autopilotTestSnapshot(first.Document.Task.ID, "immutable exact bytes", time.Now().Add(-time.Hour))
	if err := s.PutSnapshot(ctx, in, epoch); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSnapshot(ctx, in, epoch); err != nil {
		t.Fatal("identical snapshot retry", err)
	}
	changed := autopilotTestSnapshot(in.TaskID, "different bytes", in.ExpiresAt)
	changed.ID = in.ID
	if err := s.PutSnapshot(ctx, changed, epoch); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("snapshot identity changed", err)
	}
	if n, err := s.Compact(ctx, time.Now(), 128); err != nil || n != 0 {
		t.Fatal("active task input expired", n, err)
	}
	var accepted atomic.Int64
	var wg sync.WaitGroup
	for range contract.MaxSnapshots {
		wg.Go(func() {
			candidate := autopilotTestSnapshot(in.TaskID, "retained", time.Now().Add(time.Hour))
			err := s.PutSnapshot(ctx, candidate, epoch)
			if err == nil {
				accepted.Add(1)
			} else if !errors.Is(err, contract.ErrLimit) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if accepted.Load() != contract.MaxOrdinarySnapshots-1 {
		t.Fatal("concurrent snapshot cap exceeded", accepted.Load())
	}
	finish := autopilotNextWrite(t, first.Document, "cancelled")
	finish.Document.Task.State = contract.Cancelled
	if _, err := s.Save(ctx, finish); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Compact(ctx, time.Now(), 128); err != nil || n != 1 {
		t.Fatal("expired snapshot was not compacted", n, err)
	}
	out, err := s.GetSnapshot(ctx, in.TaskID, in.ID)
	if err != nil || out.Available || len(out.Content) != 0 || out.SHA256 != in.SHA256 || out.ID != in.ID {
		t.Fatal("snapshot tombstone lost identity", out, err)
	}
	if err := s.PutSnapshot(ctx, in, epoch); err != nil {
		t.Fatal("expired identical retry changed identity", err)
	}
	out, err = s.GetSnapshot(ctx, in.TaskID, in.ID)
	if err != nil || out.Available {
		t.Fatal("retry resurrected expired bytes", out, err)
	}
}

func TestLiveAutopilotRecoveryPreservesUnknownEffects(t *testing.T) {
	_, s, first := autopilotFixture(t)
	ctx := context.Background()
	w := autopilotNextWrite(t, first.Document, "accepted_work")
	w.Document.Task.State = contract.Running
	stepID, delegationID, actionID, resourceID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	w.Document.Steps[stepID] = contract.Step{ID: stepID, Role: "fuzzer", Status: "running", Input: json.RawMessage(`{}`)}
	w.Document.Delegations[stepID] = contract.Delegation{ID: delegationID, StepID: stepID, Epoch: first.Document.Task.Epoch, Status: "running"}
	w.Document.Actions[actionID] = contract.Action{ID: actionID, StepID: stepID, Kind: "start_campaign", RequestKey: "stable-operation-key", Status: "accepted"}
	w.Document.Resources[resourceID] = contract.Resource{ID: resourceID, ActionID: actionID, Kind: "campaign_run", ResourceID: uuid.NewString(), RunID: uuid.NewString(), Status: "reserved"}
	if _, err := s.Save(ctx, w); err != nil {
		t.Fatal(err)
	}
	epoch := uuid.NewString()
	if err := s.Recover(ctx, epoch); err != nil {
		t.Fatal(err)
	}
	v, err := s.Get(ctx, first.Document.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if v.Document.Task.State != contract.Interrupted || v.Document.Task.Epoch != epoch ||
		v.Document.Actions[actionID].Status != "unknown" || v.Document.Actions[actionID].RequestKey != "stable-operation-key" ||
		v.Document.Resources[resourceID].Status != "unknown" || v.Document.Delegations[stepID].Status != "interrupted" ||
		v.Document.Steps[stepID].Status != "interrupted" || v.Document.Receipts[w.Receipt.KeyHash] != w.Receipt {
		t.Fatal("restart changed effect identity or concealed uncertainty", v.Document)
	}
	late := autopilotNextWrite(t, w.Document, "late_result")
	if _, err := s.Save(ctx, late); !errors.Is(err, contract.ErrOwnership) {
		t.Fatal("old task epoch committed late result", err)
	}
	in := autopilotTestSnapshot(first.Document.Task.ID, "old owner", time.Now().Add(time.Hour))
	if err := s.PutSnapshot(ctx, in, first.Document.Task.Epoch); !errors.Is(err, contract.ErrOwnership) {
		t.Fatal("old epoch published snapshot", err)
	}
	if err := s.Recover(ctx, epoch); err != nil {
		t.Fatal(err)
	}
	again, err := s.Get(ctx, first.Document.Task.ID)
	if err != nil || again.Document.Task.Revision != v.Document.Task.Revision {
		t.Fatal("same epoch recovery repeated interruption", again, err)
	}
	if err := s.Recover(ctx, "third-epoch"); err != nil {
		t.Fatal(err)
	}
	again, err = s.Get(ctx, first.Document.Task.ID)
	if err != nil || again.Document.Task.Epoch != "third-epoch" || again.Document.Resources[resourceID].Status != "unknown" {
		t.Fatal("later restart skipped unresolved terminal task", again, err)
	}
}

func TestLiveAutopilotStopBypassesBlockedDataAndFullCapacity(t *testing.T) {
	admin := performanceDatabase(t)
	pool := config.DefaultPoolConfig()
	pool.MaxOpenConns, pool.MaxIdleConns = 2, 1
	runtime, err := OpenRuntime(os.Getenv("FFUUZZ_FIX_TEST_DSN"), zerolog.Nop(), pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	s := runtime.NewAutopilotStore()
	ctx := context.Background()
	first := autopilotCreateWrite(uuid.NewString(), "runtime-epoch")
	if _, err := s.Save(ctx, first); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.DB.Exec(`DELETE FROM autopilot_tasks WHERE id=$1`, first.Document.Task.ID) })
	var maxBytes, maxRows, maxControls int64
	if err := admin.DB.QueryRow(`SELECT max_bytes,max_rows,(SELECT max_rows FROM autopilot_control_budget WHERE id) FROM storage_budget WHERE id`).Scan(&maxBytes, &maxRows, &maxControls); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.DB.Exec(`UPDATE storage_budget SET max_bytes=$1,max_rows=$2 WHERE id`, maxBytes, maxRows)
		_, _ = admin.DB.Exec(`UPDATE autopilot_control_budget SET max_rows=$1 WHERE id`, maxControls)
	})
	if _, err := admin.DB.Exec(`UPDATE storage_budget SET max_bytes=GREATEST(used_bytes,1),max_rows=GREATEST(used_rows,1) WHERE id;
 UPDATE autopilot_control_budget SET max_rows=used_rows WHERE id`); err != nil {
		t.Fatal(err)
	}
	locked, err := admin.DB.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locked.Rollback() }()
	if _, err = locked.Exec(`SELECT id FROM storage_budget WHERE id FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	w := autopilotNextWrite(t, first.Document, "start")
	w.Document.Task.State = contract.Running
	writerContext, stopWriter := context.WithTimeout(ctx, 5*time.Second)
	defer stopWriter()
	writer := make(chan error, 1)
	go func() { _, err := s.Save(writerContext, w); writer <- err }()
	deadline := time.Now().Add(2 * time.Second)
	for runtime.DB.Stats().InUse != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if runtime.DB.Stats().InUse != 1 {
		t.Fatal("ordinary writer did not occupy data slot")
	}
	stopContext, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err = s.RequestStop(stopContext, first.Document.Task.ID); err != nil {
		t.Fatal("Stop waited for a data pool/lock or new capacity", err)
	}
	if err = locked.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err = <-writer; !errors.Is(err, contract.ErrStopped) {
		t.Fatal("writer accepted after durable Stop", err)
	}
	v, err := s.Get(ctx, first.Document.Task.ID)
	if err != nil || !v.StopRequested || v.Document.Task.Revision != first.Document.Task.Revision {
		t.Fatal("Stop latch lost or stale writer committed", v, err)
	}
}

func TestLiveAutopilotMigrationRoundTripAndQuota(t *testing.T) {
	pool, err := sqlx.Connect("postgres", migrationFixture(t, 43))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	d := &Database{DB: pool}
	var initialBytes, initialRows int64
	if err := pool.QueryRow(`SELECT used_bytes,used_rows FROM storage_budget WHERE id`).Scan(&initialBytes, &initialRows); err != nil {
		t.Fatal(err)
	}
	up, err := migrationsFS.ReadFile("migrations/044_autopilot_tasks.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	down, err := migrationsFS.ReadFile("migrations/044_autopilot_tasks.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	budgetUp, err := migrationsFS.ReadFile("migrations/045_autopilot_budgets.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	budgetDown, err := migrationsFS.ReadFile("migrations/045_autopilot_budgets.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err = pool.Exec(string(up)); err != nil {
			t.Fatal("migration up", err)
		}
		if _, err = pool.Exec(string(budgetUp)); err != nil {
			t.Fatal("budget migration up", err)
		}
		s := NewAutopilotStore(pool)
		w := autopilotCreateWrite(uuid.NewString(), "epoch")
		if _, err = s.Save(context.Background(), w); err != nil {
			t.Fatal(err)
		}
		in := autopilotTestSnapshot(w.Document.Task.ID, "retained exact request", time.Now().Add(time.Hour))
		if err = s.PutSnapshot(context.Background(), in, "epoch"); err != nil {
			t.Fatal(err)
		}
		assertBatchQuota(t, d)
		var used, actual int64
		if err = pool.QueryRow(`SELECT used_rows,(SELECT count(*) FROM autopilot_task_controls) FROM autopilot_control_budget WHERE id`).Scan(&used, &actual); err != nil || used != actual || used != 1 {
			t.Fatal("control capacity drift", used, actual, err)
		}
		if _, err = pool.Exec(`UPDATE autopilot_control_budget SET max_rows=used_rows WHERE id`); err != nil {
			t.Fatal(err)
		}
		blocked := autopilotCreateWrite(uuid.NewString(), "epoch")
		if _, err = s.Save(context.Background(), blocked); !errors.Is(err, contract.ErrLimit) {
			t.Fatal("task admitted without reserved Stop capacity", err)
		}
		if _, err = s.Get(context.Background(), blocked.Document.Task.ID); !errors.Is(err, contract.ErrNotFound) {
			t.Fatal("failed admission left partial task", err)
		}
		assertBatchQuota(t, d)
		if _, err = pool.Exec(string(budgetDown)); err != nil {
			t.Fatal("budget migration down", err)
		}
		if _, err = pool.Exec(string(down)); err != nil {
			t.Fatal("migration down", err)
		}
		assertBatchQuota(t, d)
		var afterBytes, afterRows int64
		if err = pool.QueryRow(`SELECT used_bytes,used_rows FROM storage_budget WHERE id`).Scan(&afterBytes, &afterRows); err != nil || afterBytes != initialBytes || afterRows != initialRows {
			t.Fatal("migration retained quota after dropping data", initialBytes, afterBytes, initialRows, afterRows, err)
		}
	}
}

func TestLiveAutopilotCanonicalHeadroom(t *testing.T) {
	_, s, first := autopilotFixture(t)
	w := autopilotNextWrite(t, first.Document, "large_bookkeeping")
	w.Document.Messages = []contract.Message{{ID: uuid.NewString(), Kind: "user", Text: strings.Repeat("x", contract.MaxDocumentBytes-(200<<10))}}
	if _, err := s.Save(context.Background(), w); !errors.Is(err, contract.ErrLimit) {
		t.Fatal("ordinary command spent terminal headroom", err)
	}
	w.Control = true
	if _, err := s.Save(context.Background(), w); err != nil {
		t.Fatal("reserved terminal headroom unavailable", err)
	}
}

func TestLiveAutopilotRuntimeGenerationFencesAllWrites(t *testing.T) {
	admin := performanceDatabase(t)
	runtime, err := OpenRuntime(os.Getenv("FFUUZZ_FIX_TEST_DSN"), zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	w := autopilotCreateWrite(uuid.NewString(), "task-epoch")
	if _, err = runtime.NewAutopilotStore().Save(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.DB.Exec(`DELETE FROM autopilot_tasks WHERE id=$1`, w.Document.Task.ID) })
	connector, err := pq.NewConnector(os.Getenv("FFUUZZ_FIX_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	stale := sqlx.NewDb(sql.OpenDB(ownerConnector{Connector: connector, generation: runtime.generation - 1}), "postgres")
	t.Cleanup(func() { _ = stale.Close() })
	s := NewAutopilotStore(stale)
	if _, err = s.Save(context.Background(), autopilotNextWrite(t, w.Document, "old_worker")); !errors.Is(err, contract.ErrOwnership) {
		t.Fatal("stale runtime rewrote task", err)
	}
	if err = s.RequestStop(context.Background(), w.Document.Task.ID); !errors.Is(err, contract.ErrOwnership) {
		t.Fatal("stale runtime changed Stop latch", err)
	}
	in := autopilotTestSnapshot(w.Document.Task.ID, "stale source", time.Now().Add(time.Hour))
	if err = s.PutSnapshot(context.Background(), in, "task-epoch"); !errors.Is(err, contract.ErrOwnership) {
		t.Fatal("stale runtime published snapshot", err)
	}
	if err = s.Recover(context.Background(), "old-process-epoch"); !errors.Is(err, contract.ErrOwnership) {
		t.Fatal("stale runtime adopted new task epoch", err)
	}
	_, err = stale.Exec(`UPDATE autopilot_reproduction_attempts SET document=document WHERE task_id=$1`, w.Document.Task.ID)
	normalizeAutopilotError(&err)
	if !errors.Is(err, contract.ErrOwnership) {
		t.Fatal("stale runtime could write attempt bookkeeping", err)
	}
	v, err := runtime.NewAutopilotStore().Get(context.Background(), w.Document.Task.ID)
	if err != nil || v.StopRequested || v.Document.Task.Revision != w.Document.Task.Revision {
		t.Fatal("generation fence left partially committed state", v, err)
	}
}

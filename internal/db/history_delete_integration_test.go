package db

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

type historyFixture struct {
	campaign, finding, recording, root, operation string
	runs                                          []string
}

func newHistoryFixture(t *testing.T, d *Database) historyFixture {
	t.Helper()
	ctx := context.Background()
	f := historyFixture{campaign: uuid.NewString(), finding: uuid.NewString(), recording: uuid.NewString(), operation: uuid.NewString(), root: t.TempDir()}
	t.Cleanup(func() {
		for _, q := range []string{
			"DELETE FROM history_artifact_deletions WHERE campaign_id=$1",
			"DELETE FROM findings WHERE campaign_id=$1",
			"DELETE FROM campaigns WHERE id=$1",
		} {
			if _, err := d.DB.Exec(q, f.campaign); err != nil {
				t.Errorf("clean history fixture: %v", err)
			}
		}
		_, _ = d.DB.Exec("DELETE FROM operation_requests WHERE id=$1", f.operation)
		_, _ = d.DB.Exec("DELETE FROM recordings WHERE id=$1", f.recording)
	})
	if _, err := d.DB.Exec("INSERT INTO recordings(id,created_at,target_scheme,target_host,target_port,target_path) VALUES($1,now(),'http','history.invalid',80,$2)", f.recording, "/"+f.recording); err != nil {
		t.Fatal(err)
	}
	cs, fs := NewCampaignStore(d.DB, zerolog.Nop()), d.NewFindingStore(zerolog.Nop())
	c := model.Campaign{ID: f.campaign, Name: "history deletion fixture", Status: model.CampaignCreated, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(), RecordingIDs: []string{f.recording}}
	if err := cs.Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		fresh, err := cs.GetByID(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		r := model.CampaignRun{ID: uuid.NewString(), CampaignID: c.ID, CreatedAt: time.Now().UTC(), Seed: int64(i), ConfigVersion: 1, AlgorithmVersion: model.CampaignRunAlgorithmVersion, Config: fresh.Config, RecordingIDs: fresh.RecordingIDs}
		f.runs = append(f.runs, r.ID)
		if err := cs.BeginRun(ctx, fresh, r); err != nil {
			t.Fatal(err)
		}
		if ok, err := cs.UpdateStatus(ctx, c.ID, model.CampaignStarting, model.CampaignRunning); err != nil || !ok {
			t.Fatal(ok, err)
		}
		if i == 0 {
			if err := fs.Create(ctx, model.Finding{ID: f.finding, CampaignID: c.ID, Type: model.FindingServerError, Status: model.FindingConfirmed, Signature: "history", CreatedAt: time.Now().UTC()}); err != nil {
				t.Fatal(err)
			}
		} else if err := fs.ObserveRunFinding(ctx, r.ID, c.ID, "history"); err != nil {
			t.Fatal(err)
		}
		if err := cs.CompleteRun(ctx, r.ID, model.CampaignFinished, model.ExecutionStats{TasksCompleted: 1}, "COMPLETED"); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(f.campaign, f.finding+".json")
	if err := artifactio.Write(ctx, f.root, path, []byte("private proof")); err != nil {
		t.Fatal(err)
	}
	// Keep this legacy receipt's READY defaults and zero size/digest for deletion coverage.
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO artifacts(id,finding_id,file_path,created_at,size_bytes)
 VALUES($1,$2,$3,$4,0)`, uuid.NewString(), f.finding, path, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`INSERT INTO operation_requests(id,kind,key_hash,fingerprint,status,resource_id,result,created_at,updated_at)
 VALUES($1::uuid,'create_campaign',($1::uuid)::text,'retained','COMPLETED',$2,'{"private":"preview"}',now(),now())`, f.operation, f.campaign); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestLiveHistoryCampaignDeletionAndRecovery(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	for _, partitioned := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "partitioned"}[partitioned], func(t *testing.T) {
			if err := d.SetFindingsPartitioning(ctx, partitioned); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := d.SetFindingsPartitioning(ctx, false); err != nil {
					t.Error(err)
				}
			})
			f, kept := newHistoryFixture(t, d), newHistoryFixture(t, d)
			selection := HistorySelection{CampaignID: f.campaign}
			preview, err := d.DeleteHistory(ctx, selection, f.root, false)
			if err != nil || preview.Applied || preview.Campaigns != 1 || preview.Runs != 2 || preview.Findings != 1 || preview.Artifacts != 1 || preview.PendingArtifacts != 0 {
				t.Fatal(preview, err)
			}
			if _, err := os.Stat(filepath.Join(f.root, f.campaign, f.finding+".json")); err != nil {
				t.Fatal("preview changed evidence", err)
			}
			// Cleanup remains possible at the exact retained evidence quota.
			if _, err := d.DB.Exec("UPDATE storage_budget SET max_bytes=used_bytes,max_rows=used_rows WHERE id"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = d.DB.Exec("UPDATE storage_budget SET max_bytes=1073741824,max_rows=1000000 WHERE id") })
			deleted, err := d.DeleteHistory(ctx, selection, f.root, true)
			if err != nil || !deleted.Applied || deleted.PendingArtifacts != 1 {
				t.Fatal(deleted, err)
			}
			assertBatchQuota(t, d)
			for _, query := range []string{
				"SELECT count(*) FROM campaigns WHERE id=$1",
				"SELECT count(*) FROM campaign_runs WHERE campaign_id=$1",
				"SELECT count(*) FROM findings WHERE campaign_id=$1",
				"SELECT count(*) FROM finding_occurrences WHERE campaign_id=$1",
			} {
				var remaining int
				if err := d.DB.Get(&remaining, query, f.campaign); err != nil || remaining != 0 {
					t.Fatal("selected history remains", remaining, err)
				}
			}
			var exists bool
			if err := d.DB.Get(&exists, "SELECT EXISTS(SELECT 1 FROM campaigns WHERE id=$1)", kept.campaign); err != nil || !exists {
				t.Fatal("unselected campaign lost", err)
			}
			var key, fingerprint, result string
			if err := d.DB.QueryRow("SELECT key_hash,fingerprint,result::text FROM operation_requests WHERE id=$1", f.operation).Scan(&key, &fingerprint, &result); err != nil || key != f.operation || fingerprint != "retained" || result != "null" {
				t.Fatal("idempotency tombstone lost", key, result, err)
			}
			if _, err := d.DeleteHistory(ctx, HistorySelection{CampaignID: kept.campaign}, kept.root, true); !errors.Is(err, ErrCleanupPending) {
				t.Fatal("cleanup queue grew before draining", err)
			}
			if _, err := d.CollectArtifactDeletions(ctx, kept.root); !errors.Is(err, ErrCleanupRoot) {
				t.Fatal("different root acknowledged old cleanup", err)
			}
			// Simulate a crash after unlink but before its SQL acknowledgement.
			if err := artifactio.RemoveEvidence(ctx, f.root, f.campaign, f.finding); err != nil {
				t.Fatal(err)
			}
			if n, err := d.CollectArtifactDeletions(ctx, f.root); err != nil || n != 1 {
				t.Fatal(n, err)
			}
			if n, err := d.CollectArtifactDeletions(ctx, f.root); err != nil || n != 0 {
				t.Fatal(n, err)
			}
			if _, err := os.Stat(filepath.Join(kept.root, kept.campaign, kept.finding+".json")); err != nil {
				t.Fatal("unselected proof lost", err)
			}
			assertBatchQuota(t, d)
		})
	}
}

// Failed disk cleanup must retain its SQL receipt, including legacy files that
// have no artifact row. A real runtime owner can finish the committed deletion.
func TestLiveHistoryRecoveryRetainsFailedCleanup(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	f := newHistoryFixture(t, d)
	if _, err := d.DB.Exec("DELETE FROM artifacts WHERE finding_id=$1", f.finding); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(f.root, f.campaign, f.finding+".json")
	if err := os.Rename(file, file+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(file, 0700); err != nil {
		t.Fatal(err)
	}
	deleted, err := d.DeleteHistory(ctx, HistorySelection{CampaignID: f.campaign}, f.root, true)
	if err != nil || deleted.PendingArtifacts != 1 || deleted.Artifacts != 0 {
		t.Fatal(deleted, err)
	}
	if _, err := d.CollectArtifactDeletions(ctx, f.root); err == nil {
		t.Fatal("invalid evidence directory was acknowledged")
	}
	var pending int
	if err := d.DB.Get(&pending, "SELECT count(*) FROM history_artifact_deletions WHERE campaign_id=$1", f.campaign); err != nil || pending != 1 {
		t.Fatal("failed cleanup receipt lost", pending, err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(file+".saved", file); err != nil {
		t.Fatal(err)
	}
	runtime, err := OpenRuntime(os.Getenv("FFUUZZ_FIX_TEST_DSN"), zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = runtime.Close() }()
	if n, err := runtime.CollectArtifactDeletions(ctx, f.root); err != nil || n != 1 {
		t.Fatal("new owner failed to finish cleanup", n, err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("legacy proof was retained", err)
	}
	assertBatchQuota(t, d)
}

func TestLiveHistoryRejectsUnsafeSelection(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	f := newHistoryFixture(t, d)
	if _, err := d.DB.Exec("UPDATE campaign_runs SET status='RUNNING' WHERE id=$1", f.runs[0]); err != nil {
		t.Fatal(err)
	}
	for _, apply := range []bool{false, true} {
		if _, err := d.DeleteHistory(ctx, HistorySelection{RunID: f.runs[0]}, f.root, apply); !errors.Is(err, ErrHistoryActiveRun) {
			t.Fatal("active run deletion accepted", err)
		}
		if _, err := d.DeleteHistory(ctx, HistorySelection{CampaignID: uuid.NewString()}, f.root, apply); !errors.Is(err, ErrHistoryNotFound) {
			t.Fatal("unknown selection accepted", err)
		}
	}
	// Arbitrary stored paths cannot expand the set of files that may be removed.
	if _, err := d.DB.Exec("UPDATE artifacts SET file_path='../outside.json' WHERE finding_id=$1", f.finding); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DeleteHistory(ctx, HistorySelection{CampaignID: f.campaign}, f.root, true); err == nil {
		t.Fatal("unsafe evidence path accepted")
	}
	var count int
	if err := d.DB.Get(&count, "SELECT count(*) FROM findings WHERE id=$1", f.finding); err != nil || count != 1 {
		t.Fatal("unsafe selection changed findings", count, err)
	}
	if _, err := os.Stat(filepath.Join(f.root, f.campaign, f.finding+".json")); err != nil {
		t.Fatal("unsafe selection changed evidence", err)
	}
	assertBatchQuota(t, d)
}

// Execute both migration directions on an isolated schema; a downgrade must
// fail while any filesystem work remains due and leave that receipt intact.
func TestLiveHistoryMigrationProtectsPendingCleanup(t *testing.T) {
	dsn := migrationFixture(t, 32)
	raw, err := sqlx.Connect("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	conn, err := raw.Connx(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	ctx := context.Background()
	if _, err := conn.ExecContext(ctx, "INSERT INTO history_artifact_deletions(finding_id,campaign_id,artifact_root) VALUES($1,$2,$3)", uuid.NewString(), uuid.NewString(), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	down, err := migrationsFS.ReadFile("migrations/032_history_deletion.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, string(down)); err == nil {
		t.Fatal("downgrade forgot pending file deletion")
	}
	if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := conn.GetContext(ctx, &count, "SELECT count(*) FROM history_artifact_deletions"); err != nil || count != 1 {
		t.Fatal("rejected downgrade changed cleanup", count, err)
	}
	if _, err := conn.ExecContext(ctx, "DELETE FROM history_artifact_deletions"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, string(down)); err != nil {
		t.Fatal(err)
	}
	up, err := migrationsFS.ReadFile("migrations/032_history_deletion.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, string(up)); err != nil {
		t.Fatal("cannot recreate cleanup queue", err)
	}
}

func TestLiveHistoryRunDeletionRetainsSharedEvidence(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	f := newHistoryFixture(t, d)
	if _, err := d.DeleteHistory(ctx, HistorySelection{RunID: f.runs[0]}, f.root, true); err != nil {
		t.Fatal(err)
	}
	cs := NewCampaignStore(d.DB, zerolog.Nop())
	occurrences, err := cs.FindingOccurrences(ctx, f.finding, 50, 0)
	if err != nil || len(occurrences) != 1 || occurrences[0].RunID != f.runs[1] {
		t.Fatal(occurrences, err)
	}
	var origin *string
	if err := d.DB.Get(&origin, "SELECT run_id FROM findings WHERE id=$1", f.finding); err != nil || origin != nil {
		t.Fatal("deleted origin was invented or finding lost", origin, err)
	}
	if _, err := os.Stat(filepath.Join(f.root, f.campaign, f.finding+".json")); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DeleteHistory(ctx, HistorySelection{RunID: f.runs[1]}, f.root, true); err != nil {
		t.Fatal(err)
	}
	c, err := cs.GetByID(ctx, f.campaign)
	if err != nil || c.ActiveRunID != "" {
		t.Fatal(c, err)
	}
	assertBatchQuota(t, d)
}

func TestLiveHistoryDeletionRollsBackAndRefusesActiveRuntime(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	f := newHistoryFixture(t, d)
	blocker, err := d.DB.Connx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = blocker.ExecContext(context.Background(), "SELECT pg_advisory_unlock($1)", runtimeOwnershipLock)
		_ = blocker.Close()
	})
	if _, err := blocker.ExecContext(ctx, "SELECT pg_advisory_lock($1)", runtimeOwnershipLock); err != nil {
		t.Fatal(err)
	}
	for _, apply := range []bool{false, true} {
		if _, err := d.DeleteHistory(ctx, HistorySelection{CampaignID: f.campaign}, f.root, apply); !errors.Is(err, ErrRuntimeOwned) {
			t.Fatal("live runtime allowed deletion", err)
		}
	}
	if _, err := blocker.ExecContext(ctx, "SELECT pg_advisory_unlock($1)", runtimeOwnershipLock); err != nil {
		t.Fatal(err)
	}
	if err := blocker.Close(); err != nil {
		t.Fatal(err)
	}
	// A late FK failure rolls back receipt enqueue, finding removal and previews.
	name := pq.QuoteIdentifier("history_block_" + uuid.NewString()[:8])
	if _, err := d.DB.Exec("CREATE TABLE " + name + "(campaign_id UUID REFERENCES campaigns(id))"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec("DROP TABLE " + name) })
	if _, err := d.DB.Exec("INSERT INTO "+name+" VALUES($1)", f.campaign); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DeleteHistory(ctx, HistorySelection{CampaignID: f.campaign}, f.root, true); err == nil {
		t.Fatal("dependent campaign deleted")
	}
	var findings, pending int
	if err := d.DB.Get(&findings, "SELECT count(*) FROM findings WHERE campaign_id=$1", f.campaign); err != nil {
		t.Fatal(err)
	}
	if err := d.DB.Get(&pending, "SELECT count(*) FROM history_artifact_deletions WHERE campaign_id=$1", f.campaign); err != nil || pending != 0 || findings != 1 {
		t.Fatal("partial deletion committed", findings, pending, err)
	}
	assertBatchQuota(t, d)
}

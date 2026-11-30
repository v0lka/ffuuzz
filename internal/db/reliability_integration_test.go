package db

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/corpus"
	"ffuuzz/internal/engine"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

func TestLiveCampaignArtifactPublicationAndQuotaFailure(t *testing.T) {
	d := performanceDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	logger := zerolog.Nop()
	// Exercise the same database-owned prepared reads used by the runtime.
	rs := d.NewRecordingStore(logger)
	cs := NewCampaignStore(d.DB, logger)
	fs := d.NewFindingStore(logger)
	as := NewArtifactStore(d.DB, logger)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer target.Close()
	id := uuid.NewString()
	session := model.RecordingSession{ID: id, SchemaVersion: 1, CreatedAt: time.Now(), Target: model.TargetInfo{Scheme: "http", Host: "campaign.invalid", Port: 80, Path: "/probe"}, Entries: []model.Exchange{{RequestID: "probe", StartedAt: time.Now(), Request: model.RequestData{Method: "GET", Path: "/probe"}, Response: model.ResponseData{Status: 200}}}}
	if _, err := rs.Upsert(ctx, session); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM recordings WHERE id=$1`, id) })
	dir := t.TempDir()
	// Accept both ordinary and batched persistence through the complete engine.
	for _, mode := range []struct{ full, batch, stop bool }{{false, false, false}, {true, false, false}, {false, true, false}, {true, true, false}, {false, true, true}} {
		full := mode.full
		c := model.Campaign{ID: uuid.NewString(), Name: "publication acceptance", Status: model.CampaignCreated, CreatedAt: time.Now(), UpdatedAt: time.Now(), RecordingIDs: []string{id}, Config: model.CampaignConfig{Target: model.TargetURL{BaseURL: target.URL}, Limits: model.CampaignLimits{Workers: 1, MaxTests: 1, ReqTimeoutMs: 1000}, Anomaly: model.AnomalyConfig{Detect5xx: true}}}
		if err := cs.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = d.DB.Exec(`DELETE FROM findings WHERE campaign_id=$1`, c.ID)
			_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, c.ID)
		})
		maxBytes := int64(1 << 20)
		if full {
			maxBytes = 1
		}
		budget, err := artifactio.NewBudget(dir, maxBytes, 20)
		if err != nil {
			t.Fatal(err)
		}
		observed := &observedFindingBatchStore{FindingStore: fs}
		release := make(chan struct{})
		var unblockOnce sync.Once
		unblock := func() { unblockOnce.Do(func() { close(release) }) }
		t.Cleanup(unblock)
		if mode.stop {
			observed.entered, observed.release = make(chan struct{}), release
		}
		e := engine.NewEngine(cs, observed, as, corpus.NewManager(rs, logger), dir, logger, engine.WithArtifactWriter(budget.Write), engine.WithFindingBatching(mode.batch))
		if err := e.StartCampaign(ctx, &c); err != nil {
			t.Fatal(err)
		}
		// Stop must await an accepted SQL outcome, then publish its evidence file.
		if mode.stop {
			select {
			case <-observed.entered:
			case <-ctx.Done():
				t.Fatal("batch not dispatched")
			}
			short, done := context.WithTimeout(ctx, 20*time.Millisecond)
			if err := e.StopAll(short); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("shutdown abandoned accepted SQL insert", err)
			}
			done()
			unblock()
		}
		for e.IsRunning(c.ID) {
			select {
			case <-ctx.Done():
				t.Fatal("campaign did not terminate")
			case <-time.After(time.Millisecond):
			}
		}
		if err := e.StopAll(ctx); err != nil {
			t.Fatal(err)
		}
		if (observed.calls.Load() > 0) != mode.batch {
			t.Fatal("engine ignored finding batching configuration", mode.batch, observed.calls.Load())
		}
		stored, err := cs.GetByID(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		want := model.CampaignFinished
		if full {
			want = model.CampaignFailed
		}
		if mode.stop {
			want = model.CampaignStopped
		}
		if stored.Status != want {
			t.Fatal("incorrect persisted campaign outcome", stored.Status, want)
		}
		findings, err := fs.ListAll(ctx, c.ID, "", "", nil, 10, 0)
		if err != nil || len(findings) != 1 {
			t.Fatal("finding was lost", len(findings), err)
		}
		a, err := as.GetByFindingID(ctx, findings[0].ID)
		if err != nil || a == nil {
			t.Fatal("receipt was lost", a, err)
		}
		if full {
			if a.State != "FAILED" || a.ErrorCode != "WRITE_FAILED" {
				t.Fatal("quota failure hidden", a)
			}
			continue
		}
		if a.State != "READY" || a.SHA256 == "" {
			t.Fatal("publication not committed", a)
		}
		data, err := artifactio.ReadVerified(ctx, dir, a.FilePath, a.SizeBytes, a.SHA256)
		if err != nil {
			t.Fatal(err)
		}
		var payload model.ArtifactPayload
		if err := json.Unmarshal(data, &payload); err != nil || payload.FindingID != findings[0].ID || payload.CampaignID != c.ID {
			t.Fatal("evidence/receipt mismatch", err)
		}
	}
}

func TestLiveArtifactPublicationAtomicityAndRestartRecovery(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	campaign := uuid.NewString()
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO campaigns(id,name) VALUES($1,'artifact reliability')`, campaign); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.DB.Exec(`DELETE FROM findings WHERE campaign_id=$1`, campaign)
		_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, campaign)
	})
	fs := NewFindingStore(d.DB, zerolog.Nop())
	as := NewArtifactStore(d.DB, zerolog.Nop())
	dir := t.TempDir()
	makeFinding := func() model.Finding {
		return model.Finding{ID: uuid.NewString(), CampaignID: campaign, Signature: uuid.NewString(), Type: model.FindingServerError, Status: model.FindingConfirmed, Severity: model.SeverityHigh, OWASPCategory: model.OWASPCatUncategorized, Method: "GET", Endpoint: "/probe", CreatedAt: time.Now().UTC()}
	}
	f := makeFinding()
	a := model.Artifact{ID: uuid.NewString(), FindingID: f.ID, FilePath: filepath.Join(campaign, f.ID+".json"), CreatedAt: time.Now().UTC()}
	if err := fs.CreateWithArtifact(ctx, f, a); err != nil {
		t.Fatal(err)
	}
	if receipt, err := as.GetByFindingID(ctx, f.ID); err != nil || receipt.State != "PENDING" {
		t.Fatal(receipt, err)
	}
	payload := model.ArtifactPayload{FindingID: f.ID, CampaignID: campaign}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, campaign), 0700); err != nil {
		t.Fatal(err)
	}
	staging := filepath.Join(dir, a.FilePath+".interrupted")
	if err := os.WriteFile(staging, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staging, filepath.Join(dir, a.FilePath)); err != nil {
		t.Fatal(err)
	}
	// Interrupted after rename, before file/directory durability confirmation.
	// Recovery must sync the existing file and parents without replacing it.
	before, err := os.Stat(filepath.Join(dir, a.FilePath))
	if err != nil {
		t.Fatal(err)
	}
	if err := as.Recover(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Stat(filepath.Join(dir, a.FilePath)); err != nil || !os.SameFile(before, after) {
		t.Fatal("recovery replaced evidence instead of syncing it", err)
	}
	receipt, err := as.GetByFindingID(ctx, f.ID)
	if err != nil || receipt.State != "READY" || receipt.SHA256 != artifactio.Digest(data) {
		t.Fatal(receipt, err)
	}
	if _, err := artifactio.ReadVerified(ctx, dir, receipt.FilePath, receipt.SizeBytes, receipt.SHA256); err != nil {
		t.Fatal(err)
	}
	// A repeated acknowledgement and a stale failure must retain the same durable evidence.
	for _, update := range []model.Artifact{*receipt, {FindingID: f.ID, State: "FAILED", ErrorCode: "WRITE_FAILED"}} {
		if err := as.SetPublication(ctx, update); err != nil {
			t.Fatal(err)
		}
	}
	if stored, err := as.GetByFindingID(ctx, f.ID); err != nil || stored.State != "READY" || stored.SHA256 != receipt.SHA256 || stored.SizeBytes != receipt.SizeBytes || stored.ErrorCode != "" {
		t.Fatal("stale failure erased durable evidence", stored, err)
	}
	if err := as.Recover(ctx, dir); err != nil {
		t.Fatal("repeated recovery", err)
	}
	missing := makeFinding()
	a2 := a
	a2.ID = uuid.NewString()
	a2.FindingID = missing.ID
	a2.FilePath = filepath.Join(campaign, missing.ID+".json")
	if err := fs.CreateWithArtifact(ctx, missing, a2); err != nil {
		t.Fatal(err)
	}
	if err := as.Recover(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if receipt, err := as.GetByFindingID(ctx, missing.ID); err != nil || receipt.State != "FAILED" || receipt.ErrorCode != "MISSING_EVIDENCE" {
		t.Fatal(receipt, err)
	}
	broken := makeFinding()
	invalid := a
	invalid.ID = "invalid-uuid"
	if err := fs.CreateWithArtifact(ctx, broken, invalid); err == nil {
		t.Fatal("invalid receipt accepted")
	}
	if stored, err := fs.GetByID(ctx, broken.ID); err != nil || stored != nil {
		t.Fatal("finding committed without its receipt", stored, err)
	}
	if err := os.WriteFile(filepath.Join(dir, a.FilePath), []byte("altered"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := artifactio.ReadVerified(ctx, dir, receipt.FilePath, receipt.SizeBytes, receipt.SHA256); err == nil {
		t.Fatal("changed evidence accepted")
	}
	// Simulate an interrupted receipt while retaining the expected digest of corrupted bytes.
	if _, err := d.DB.ExecContext(ctx, `UPDATE artifacts SET state='PENDING' WHERE finding_id=$1`, f.ID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := as.Recover(ctx, dir); err != nil {
			t.Fatal(err)
		}
		stored, err := as.GetByFindingID(ctx, f.ID)
		if err != nil || stored.State != "FAILED" || stored.ErrorCode != "INVALID_EVIDENCE" || stored.SHA256 != receipt.SHA256 {
			t.Fatal("recovery forgot expected digest", stored, err)
		}
	}
}

func TestLiveCorpusPreflightAndExplicitHistoryCompaction(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	id := uuid.NewString()
	if _, err := d.DB.Exec(`INSERT INTO campaigns(id,name) VALUES($1,'retention')`, id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.DB.Exec(`DELETE FROM findings WHERE campaign_id=$1`, id)
		_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, id)
		_, _ = d.DB.Exec(`DELETE FROM recordings WHERE id=$1`, id)
		_, _ = d.DB.Exec(`DELETE FROM operation_requests WHERE id=$1`, id)
		_, _ = d.DB.Exec(`DELETE FROM crawl_jobs WHERE id=$1`, id)
	})
	store := NewRecordingStore(d.DB, zerolog.Nop())
	session := model.RecordingSession{ID: id, SchemaVersion: 1, CreatedAt: time.Now(), Target: model.TargetInfo{Scheme: "http", Host: "retention.invalid", Port: 80, Path: "/"}, Entries: []model.Exchange{{RequestID: "retained", StartedAt: time.Now(), Request: model.RequestData{Method: "POST", Path: "/", BodyB64: strings.Repeat("eA==", 1024)}}}}
	if _, err := store.Upsert(ctx, session); err != nil {
		t.Fatal(err)
	}
	limits := model.DefaultStorageLimits()
	limits.CorpusBytes = 512
	if rows, err := store.readCorpusReference(ctx, []string{id}, limits); !errors.Is(err, model.ErrStorageLimit) || rows != nil {
		t.Fatal("oversized corpus loaded", len(rows), err)
	}
	limits.CorpusBytes = 1 << 20
	limits.CorpusExchanges = 1
	if _, err := store.readCorpusReference(ctx, []string{id, id}, limits); !errors.Is(err, model.ErrStorageLimit) {
		t.Fatal("duplicate corpus bypassed entry cap", err)
	}
	if rows, err := store.readCorpusReference(ctx, []string{id}, limits); err != nil || len(rows) != 1 || rows[0].Entries[0].Request.BodyB64 != session.Entries[0].Request.BodyB64 {
		t.Fatal("valid corpus changed", err)
	}
	old := time.Now().Add(-7 * 24 * time.Hour)
	if _, err := d.DB.Exec(`INSERT INTO baseline_snapshots(campaign_id,request_key,measured_at,measured_at_ns,expires_at,snapshot) VALUES($1,$2,$3,0,$3,'{}')`, id, strings.Repeat("a", 64), old); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`INSERT INTO crawl_jobs(id,status,created_at,updated_at,snapshot) VALUES($1,'FINISHED',$2,$2,'{}')`, id, old); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`INSERT INTO operation_requests(id,kind,key_hash,fingerprint,status,result,created_at,updated_at) VALUES($1,'import',$2,'retained-fingerprint','COMPLETED','{"preview":"retained"}',$3,$3)`, id, id, old); err != nil {
		t.Fatal(err)
	}
	f := model.Finding{ID: uuid.NewString(), CampaignID: id, Signature: id, Type: model.FindingServerError, Status: model.FindingConfirmed, Severity: model.SeverityHigh, OWASPCategory: model.OWASPCatUncategorized, Method: "GET", Endpoint: "/", CreatedAt: old}
	fs := NewFindingStore(d.DB, zerolog.Nop())
	if err := fs.Create(ctx, f); err != nil {
		t.Fatal(err)
	}
	if err := claimFixtureReproduction(ctx, fs, f.ID); err != nil {
		t.Fatal(err)
	}
	if err := fs.RecoverReproductions(ctx); err != nil {
		t.Fatal(err)
	}
	if err := d.CompactHistory(ctx, time.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var n int
	for _, query := range []string{`SELECT COUNT(*) FROM baseline_snapshots WHERE campaign_id=$1`, `SELECT COUNT(*) FROM crawl_jobs WHERE id=$1`} {
		if err := d.DB.Get(&n, query, id); err != nil || n != 0 {
			t.Fatal("expired metadata retained", n, err)
		}
	}
	var key, fingerprint, result, status string
	if err := d.DB.QueryRow(`SELECT key_hash,fingerprint,result::text,status FROM operation_requests WHERE id=$1`, id).Scan(&key, &fingerprint, &result, &status); err != nil || key != id || fingerprint != "retained-fingerprint" || result != "null" || status != "COMPLETED" {
		t.Fatal("idempotency tombstone lost", err)
	}
	if stored, err := fs.GetByID(ctx, f.ID); err != nil || stored == nil || stored.ReproduceStatus != "FAILED" {
		t.Fatal("finding/reproduction recovery lost", stored, err)
	}
	if stored, err := store.GetByID(ctx, id, true, 0); err != nil || stored == nil || len(stored.Entries) != 1 {
		t.Fatal("recording removed by maintenance", err)
	}
}

func TestLiveStorageQuotaConcurrentWritesRollbackAndRelease(t *testing.T) {
	d := performanceDatabase(t)
	schema := "quota_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := d.DB.Exec(`CREATE SCHEMA ` + pq.QuoteIdentifier(schema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`DROP SCHEMA ` + pq.QuoteIdentifier(schema) + ` CASCADE`) })
	u, err := url.Parse(os.Getenv("FFUUZZ_FIX_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema+",public")
	u.RawQuery = q.Encode()
	isolate, err := sqlx.Connect("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = isolate.Close() }()
	// Independent quota row prevents this test changing other packages' limits.
	_, err = isolate.Exec(`CREATE TABLE storage_budget(LIKE public.storage_budget INCLUDING ALL);
 INSERT INTO storage_budget(id,max_bytes,max_rows) VALUES(TRUE,10000,5);
 CREATE TABLE quota_records(id INTEGER PRIMARY KEY,payload TEXT,status TEXT,resource_id TEXT NOT NULL DEFAULT '')`)
	if err != nil {
		t.Fatal(err)
	}
	// Exercise the current production statement triggers in this isolated schema.
	installStatementQuota(t, isolate, "quota_records")
	var accepted atomic.Int64
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := isolate.Exec(`INSERT INTO quota_records(id,payload,status) VALUES($1,'payload','RUNNING')`, i)
			if err == nil {
				accepted.Add(1)
				return
			}
			var pg *pq.Error
			if !errors.As(err, &pg) || pg.Code != "53100" {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if accepted.Load() != 5 {
		t.Fatalf("quota accepted %d instead of five", accepted.Load())
	}
	var count, used int64
	if err := isolate.Get(&count, `SELECT COUNT(*) FROM quota_records`); err != nil {
		t.Fatal(err)
	}
	if err := isolate.Get(&used, `SELECT used_rows FROM storage_budget`); err != nil {
		t.Fatal(err)
	}
	if count != 5 || used != 5 {
		t.Fatal("quota and persisted rows diverged", count, used)
	}
	if _, err := isolate.Exec(`UPDATE quota_records SET payload=repeat('x',10000)`); err == nil {
		t.Fatal("byte quota bypassed")
	}
	if _, err := isolate.Exec(`UPDATE quota_records SET status='STOPPED',resource_id=$1`, uuid.NewString()); err != nil {
		t.Fatal("terminal transition blocked at capacity", err)
	}
	if _, err := isolate.Exec(`DELETE FROM quota_records`); err != nil {
		t.Fatal(err)
	}
	if err := isolate.Get(&used, `SELECT used_rows FROM storage_budget`); err != nil || used != 0 {
		t.Fatal("deleted capacity not released", used, err)
	}
	var bytes int64
	if err := isolate.Get(&bytes, `SELECT used_bytes FROM storage_budget`); err != nil || bytes != 0 {
		t.Fatal("byte accounting drift", bytes, err)
	}

	// Complete a real durable operation at an exactly full byte/row budget.
	// Its optional preview may be omitted, but its effect must never repeat.
	if _, err := isolate.Exec(`CREATE TABLE operation_requests(LIKE public.operation_requests INCLUDING ALL)`); err != nil {
		t.Fatal(err)
	}
	installStatementQuota(t, isolate, "operation_requests")
	svc := operations.NewEphemeral(operations.Config{Ledger: NewOperationStore(isolate)})
	defer func() { _ = svc.Close(context.Background()) }()
	var effects atomic.Int64
	resourceID := uuid.NewString()
	run := func(context.Context) (string, any, error) {
		effects.Add(1)
		_, err := isolate.Exec(`UPDATE storage_budget SET max_bytes=used_bytes,max_rows=used_rows`)
		return resourceID, map[string]string{"preview": strings.Repeat("x", 1024)}, err
	}
	receipt, err := svc.SubmitResult(context.Background(), "quota-preview", "test", nil, run)
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(2 * time.Second)
	for {
		stored, err := svc.Operation(context.Background(), receipt.ID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Status == "COMPLETED" {
			if stored.ResourceID != resourceID || stored.ErrorCode != "PREVIEW_STORAGE_LIMIT" || string(stored.Result) != "null" {
				t.Fatal("terminal receipt lost", stored)
			}
			break
		}
		if time.Now().After(until) {
			t.Fatal("operation stuck at capacity", stored)
		}
		time.Sleep(time.Millisecond)
	}
	retried, err := svc.SubmitResult(context.Background(), "quota-preview", "test", nil, run)
	if err != nil || retried.ID != receipt.ID || effects.Load() != 1 {
		t.Fatal("quota retried side effect", effects.Load(), err)
	}
}

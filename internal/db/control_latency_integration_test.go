package db

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/config"
	"ffuuzz/internal/corpus"
	"ffuuzz/internal/engine"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"
)

func controlReceipt(kind string) operations.Operation {
	now := time.Now().UTC()
	return operations.Operation{ID: uuid.NewString(), Kind: kind, KeyHash: uuid.NewString(), Fingerprint: "fixture", ResourceID: uuid.NewString(), Status: "QUEUED", CreatedAt: now, UpdatedAt: now}
}

// Acceptance reaches an actual in-flight HTTP replay while evidence commits are blocked.
func TestLiveStopCancelsTargetBeforeEvidenceLockIsReleased(t *testing.T) {
	admin := performanceDatabase(t)
	// One data slot and one reserved slot make starvation deterministic.
	pool := config.DefaultPoolConfig()
	pool.MaxOpenConns, pool.MaxIdleConns = 2, 1
	d, err := OpenRuntime(os.Getenv("FFUUZZ_FIX_TEST_DSN"), zerolog.Nop(), pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if d.DB.Stats().MaxOpenConnections != 1 || d.control.Stats().MaxOpenConnections != 1 {
		t.Fatal("minimum pool lost its data or control capacity")
	}
	entered, canceled := make(chan struct{}), make(chan struct{})
	var enterOnce, cancelOnce sync.Once
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		enterOnce.Do(func() { close(entered) })
		<-r.Context().Done()
		cancelOnce.Do(func() { close(canceled) })
	}))
	defer target.Close()
	cs, rs := NewCampaignStore(d.DB, zerolog.Nop()), d.NewRecordingStore(zerolog.Nop())
	seed := model.RecordingSession{ID: uuid.NewString(), Kind: model.RecordingIndependent, Source: "json", SchemaVersion: 1, CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "http", Host: uuid.NewString() + ".cancel.invalid", Port: 80, Path: "/test"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now().UTC(), Request: model.RequestData{Method: "POST", Path: "/test", Headers: map[string][]string{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"value":1}`))}, Response: model.ResponseData{Status: 200}}}}
	if _, err := rs.Upsert(context.Background(), seed); err != nil {
		t.Fatal(err)
	}
	c := model.Campaign{ID: uuid.NewString(), Name: "cancel during data lock", Status: model.CampaignCreated, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(), RecordingIDs: []string{seed.ID}, Config: model.CampaignConfig{Target: model.TargetURL{BaseURL: target.URL}, Limits: model.CampaignLimits{Workers: 1, RPS: 100, MaxTests: 100, ReqTimeoutMs: 10000}, Mutations: model.MutationConfig{JSONBody: true, Intensity: 1}}}
	if err := cs.Create(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.DB.Exec(`DELETE FROM operation_requests WHERE resource_id=$1`, c.ID)
		_, _ = d.DB.Exec(`DELETE FROM findings WHERE campaign_id=$1`, c.ID)
		_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, c.ID)
		_, _ = d.DB.Exec(`DELETE FROM recordings WHERE id=$1`, seed.ID)
	})
	eng := engine.NewEngine(cs, d.NewFindingStore(zerolog.Nop()), NewArtifactStore(d.DB, zerolog.Nop()), corpus.NewManager(rs, zerolog.Nop()), t.TempDir(), zerolog.Nop())
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := eng.StopAll(ctx); err != nil {
			t.Error(err)
		}
	}()
	ledger := d.NewOperationStore()
	svc, err := operations.New(operations.Config{Campaigns: cs, StopCampaigns: d, Runner: eng, Ledger: ledger, RunControls: d.NewRunControlStore(), CancelRun: func(r model.RunControl) { eng.CancelRun(r.ResourceID, r.RunID) }})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := svc.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	start, err := svc.SubmitCampaignStart(context.Background(), operations.CampaignAction{CampaignID: c.ID, RequestKey: uuid.NewString()})
	if err != nil || start.RunID == "" {
		t.Fatal(start, err)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("campaign did not reach target")
	}
	if got := activeRunID(t, cs, c.ID); got != start.RunID {
		t.Fatal("engine changed reserved identity", got, start.RunID)
	}
	filler := controlReceipt("stop_campaign")
	filler.ResourceID = c.ID
	if _, _, err := ledger.Claim(context.Background(), filler); err != nil {
		t.Fatal(err)
	}
	// Fill the finite journal too: this reserved stop needs no new receipt row.
	if _, err := admin.DB.Exec(`UPDATE control_budget SET max_rows=GREATEST(used_rows,1)`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.DB.Exec(`UPDATE control_budget SET max_rows=100000`) })
	runID := activeRunID(t, cs, c.ID)
	locked, err := admin.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer locked.Rollback() //nolint:errcheck // Unlock before services are drained.
	if _, err := locked.Exec(`SELECT id FROM storage_budget WHERE id FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	// Occupy every ordinary connection with a genuine blocked data writer.
	writerCtx, stopWriter := context.WithTimeout(context.Background(), 10*time.Second)
	defer stopWriter()
	writer := make(chan error, 1)
	go func() {
		_, err := d.DB.ExecContext(writerCtx, `UPDATE campaigns SET tests_done=tests_done WHERE false`)
		writer <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for d.DB.Stats().InUse != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if d.DB.Stats().InUse != 1 {
		t.Fatal("data pool was not exhausted")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	command, err := svc.SubmitCampaignStop(ctx, operations.CampaignAction{CampaignID: c.ID, RunID: runID, RequestKey: uuid.NewString()})
	if err != nil || command == nil {
		t.Fatal("stop was not accepted while evidence was locked", err)
	}
	again, err := svc.SubmitCampaignStop(ctx, operations.CampaignAction{CampaignID: c.ID, RunID: runID, RequestKey: uuid.NewString()})
	if err != nil || again.ID != command.ID {
		t.Fatal("run-scoped retry", again, err)
	}
	if previous, err := svc.Operation(ctx, command.ID); err != nil || previous == nil {
		t.Fatal("reserved receipt polling", previous, err)
	}
	select {
	case <-canceled:
	case <-ctx.Done():
		t.Fatal("accepted stop did not cancel target before releasing the data lock")
	}
	if err := locked.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-writer; err != nil {
		t.Fatal("data writer did not resume", err)
	}
	// Final state persistence may wait for data capacity; it follows cancellation.
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		got, err := svc.Operation(context.Background(), command.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status == "COMPLETED" {
			return
		}
		if got.Status == "FAILED" {
			t.Fatal(got)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("stop receipt was not completed after unlocking data")
}

// Hold the data lock until every control write has committed; timing cannot fake independence.
func TestLiveControlReceiptsBypassLockedEvidence(t *testing.T) {
	d := performanceDatabase(t)
	pool, err := sqlx.Connect("postgres", os.Getenv("FFUUZZ_FIX_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := pool.Close(); err != nil {
			t.Error(err)
		}
	}()
	pool.SetMaxOpenConns(1)
	ledger := NewOperationStore(pool)
	ordinary := controlReceipt("start_campaign")
	if _, _, err := ledger.Claim(context.Background(), ordinary); err != nil {
		t.Fatal(err)
	}
	ids := []string{ordinary.ID}
	t.Cleanup(func() {
		for _, id := range ids {
			_, _ = d.DB.Exec(`DELETE FROM operation_requests WHERE id=$1`, id)
		}
	})
	locked, err := d.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer locked.Rollback() //nolint:errcheck // The lock is released before fixture cleanup.
	if _, err := locked.Exec(`SELECT id FROM storage_budget WHERE id FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for _, kind := range []string{"stop_campaign", "stop_crawl", "stop_grpc_campaign"} {
		o := controlReceipt(kind)
		ids = append(ids, o.ID)
		if _, created, err := ledger.Claim(ctx, o); err != nil || !created {
			t.Fatal("control acceptance waited for evidence", kind, created, err)
		}
		o.Status, o.Result = "COMPLETED", json.RawMessage(`{"stopped":true}`)
		if err := ledger.Update(ctx, o); err != nil {
			t.Fatal("control completion waited for evidence", kind, err)
		}
		if got, created, err := ledger.Claim(ctx, o); err != nil || created || got.Status != "COMPLETED" {
			t.Fatal("settled retry changed while data was locked", got, created, err)
		}
		var mode string
		if err := pool.GetContext(ctx, &mode, `SELECT COALESCE(current_setting('ffuuzz.control_operation',TRUE),'')`); err != nil || mode == "on" {
			t.Fatal("transaction mode leaked into the connection pool", mode, err)
		}
	}
	// Ordinary admission keeps its data quota and remains cancelable while waiting.
	short, finish := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer finish()
	if _, _, err := ledger.Claim(short, controlReceipt("start_campaign")); err == nil || short.Err() == nil {
		t.Fatal("ordinary admission bypassed data locking", err)
	}
	if err := locked.Rollback(); err != nil {
		t.Fatal(err)
	}
	assertBatchQuota(t, d)
}

// A routing hint never grants ordinary writes a way around their own quota.
func TestLiveControlLaneRejectsOrdinaryAndMixedJournalWrites(t *testing.T) {
	d := performanceDatabase(t)
	ledger := NewOperationStore(d.DB)
	o := controlReceipt("start_campaign")
	if _, _, err := ledger.Claim(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM operation_requests WHERE id=$1`, o.ID) })
	for _, query := range []string{
		`INSERT INTO operation_requests(id,kind,key_hash,fingerprint,status,created_at,updated_at) VALUES(gen_random_uuid(),'start_campaign',gen_random_uuid()::text,'fixture','QUEUED',now(),now())`,
		`UPDATE operation_requests SET status='RUNNING' WHERE id='` + o.ID + `'`,
		`UPDATE operation_requests SET kind='stop_campaign' WHERE id='` + o.ID + `'`,
		`DELETE FROM operation_requests WHERE id='` + o.ID + `'`,
		`INSERT INTO operation_requests(id,kind,key_hash,fingerprint,status,created_at,updated_at) SELECT gen_random_uuid(),kind,gen_random_uuid()::text,'fixture','QUEUED',now(),now() FROM unnest(ARRAY['stop_campaign','start_campaign']) kind`,
	} {
		tx, err := d.DB.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`SET LOCAL ffuuzz.control_operation='on'`); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		_, err = tx.Exec(query)
		_ = tx.Rollback()
		if err == nil || !strings.Contains(err.Error(), "FFUUZZ_CONTROL_ONLY") {
			t.Fatal("control lane admitted ordinary journal data", query, err)
		}
		assertBatchQuota(t, d)
	}
	// The original ordinary receipt and state survived all rejected attempts.
	if got, err := ledger.Get(context.Background(), o.ID); err != nil || got.Kind != o.Kind || got.Status != "QUEUED" {
		t.Fatal(got, err)
	}
}

// Independent capacity remains strict without preventing ordinary commands or settled retries.
func TestLiveIndependentControlQuotaIsEnforced(t *testing.T) {
	d := performanceDatabase(t)
	ledger := NewOperationStore(d.DB)
	var maxRows int64
	if err := d.DB.Get(&maxRows, `SELECT max_rows FROM control_budget WHERE id`); err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	t.Cleanup(func() {
		_, _ = d.DB.Exec(`UPDATE control_budget SET max_rows=$1 WHERE id`, maxRows)
		for _, id := range ids {
			_, _ = d.DB.Exec(`DELETE FROM operation_requests WHERE id=$1`, id)
		}
	})
	if _, err := d.DB.Exec(`UPDATE control_budget SET max_rows=used_rows+1 WHERE id`); err != nil {
		t.Fatal(err)
	}
	o := controlReceipt("stop_campaign")
	ids = append(ids, o.ID)
	if _, _, err := ledger.Claim(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ledger.Claim(context.Background(), controlReceipt("stop_campaign")); operations.PublicError(err).Code != "STORAGE_LIMIT" {
		t.Fatal("control capacity was bypassed", err)
	}
	if _, created, err := ledger.Claim(context.Background(), o); err != nil || created {
		t.Fatal("full control capacity rejected an existing receipt", created, err)
	}
	ordinary := controlReceipt("start_campaign")
	ids = append(ids, ordinary.ID)
	if _, _, err := ledger.Claim(context.Background(), ordinary); err != nil {
		t.Fatal("control capacity blocked ordinary data admission", err)
	}
	assertBatchQuota(t, d)
}

// Upgrade and rollback preserve receipts and the independent limits selected before migration.
func TestLiveIndependentControlQuotaMigrationRoundTrip(t *testing.T) {
	raw, err := sqlx.Connect("postgres", migrationFixture(t, 35))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := raw.Close(); err != nil {
			t.Error(err)
		}
	}()
	ledger := NewOperationStore(raw)
	for _, kind := range []string{"start_campaign", "stop_campaign", "stop_grpc_campaign", "stop_crawl"} {
		if _, _, err := ledger.Claim(context.Background(), controlReceipt(kind)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.Exec(`UPDATE storage_budget SET max_control_rows=17,max_control_bytes=123456 WHERE id`); err != nil {
		t.Fatal(err)
	}
	const snapshot = `SELECT jsonb_build_object('receipts',(SELECT jsonb_agg(o ORDER BY id) FROM operation_requests o),'budget',(SELECT to_jsonb(b) FROM storage_budget b))::text`
	var before, after string
	if err := raw.Get(&before, snapshot); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"036_independent_control_budget.up.sql", "036_independent_control_budget.down.sql", "036_independent_control_budget.up.sql"} {
		source, err := migrationsFS.ReadFile("migrations/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := raw.Exec(string(source)); err != nil {
			t.Fatal(file, err)
		}
		if strings.HasSuffix(file, ".down.sql") {
			if err := raw.Get(&after, snapshot); err != nil || before != after {
				t.Fatal("rollback changed receipts or budget", before, after, err)
			}
		} else {
			var rows, bytes int64
			if err := raw.QueryRow(`SELECT max_rows,max_bytes FROM control_budget WHERE id`).Scan(&rows, &bytes); err != nil || rows != 17 || bytes != 123456 {
				t.Fatal("migration lost control limits", rows, bytes, err)
			}
			assertBatchQuota(t, &Database{DB: raw})
		}
	}
}

func activeRunID(t *testing.T, s *CampaignStore, id string) string {
	t.Helper()
	c, err := s.GetByID(context.Background(), id)
	if err != nil || c == nil {
		t.Fatal(c, err)
	}
	return c.ActiveRunID
}

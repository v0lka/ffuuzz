package db

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/model"
	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

type browserCaptureDatabaseFixture struct {
	db    *Database
	admin *sqlx.DB
	dsn   string
}

// Never migrate or acquire runtime ownership in the fixture's root schema.
func browserCaptureDatabase(t *testing.T) browserCaptureDatabaseFixture {
	t.Helper()
	base := os.Getenv("FFUUZZ_FIX_TEST_DSN")
	if base == "" {
		if os.Getenv("FFUUZZ_REQUIRE_DB_TESTS") == "1" {
			t.Fatal("FFUUZZ_FIX_TEST_DSN is required")
		}
		t.Skip("dedicated local acceptance database required")
	}
	u, err := url.Parse(base)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/ffuuzz_fixes_acceptance" {
		t.Fatal("dedicated local acceptance database required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	root, err := sqlx.ConnectContext(ctx, "postgres", base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	schema := "browser_capture_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := root.ExecContext(ctx, `CREATE SCHEMA `+pq.QuoteIdentifier(schema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if _, err := root.ExecContext(cleanup, `DROP SCHEMA `+pq.QuoteIdentifier(schema)+` CASCADE`); err != nil {
			t.Error(err)
		}
	})
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	dsn := u.String()
	browserCaptureMigrate(t, dsn, 51)
	open := func() *sqlx.DB {
		pool, err := sqlx.ConnectContext(ctx, "postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pool.Close() })
		return pool
	}
	data, control, admin := open(), open(), open()
	data.SetMaxOpenConns(1)
	control.SetMaxOpenConns(1)
	// Separate one-slot pools exercise the constructor's reserved control lane.
	return browserCaptureDatabaseFixture{db: &Database{DB: data, control: control, logger: zerolog.Nop()}, admin: admin, dsn: dsn}
}

func browserCaptureMigrate(t *testing.T, dsn string, version uint) {
	t.Helper()
	source, err := iofs.New(migrationsFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	m, err := migrate.NewWithSourceInstance("iofs", source, dsn)
	if err != nil {
		_ = source.Close()
		t.Fatal(err)
	}
	migrationErr := m.Migrate(version)
	sourceErr, databaseErr := m.Close()
	if migrationErr != nil && !errors.Is(migrationErr, migrate.ErrNoChange) || sourceErr != nil || databaseErr != nil {
		t.Fatal(migrationErr, sourceErr, databaseErr)
	}
}

type browserQuota struct{ dataBytes, dataRows, controlBytes, controlRows int64 }

func browserCaptureQuota(t *testing.T, db *sqlx.DB) browserQuota {
	t.Helper()
	var q browserQuota
	if err := db.QueryRow(`SELECT s.used_bytes,s.used_rows,c.used_bytes,c.used_rows FROM storage_budget s CROSS JOIN control_budget c WHERE s.id AND c.id`).Scan(&q.dataBytes, &q.dataRows, &q.controlBytes, &q.controlRows); err != nil {
		t.Fatal(err)
	}
	var tables []string
	if err := db.Select(&tables, `SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname=current_schema() AND c.relkind IN ('r','p') AND NOT c.relispartition
 AND EXISTS(SELECT 1 FROM pg_trigger t WHERE t.tgrelid=c.oid AND t.tgname IN ('storage_budget_insert','storage_budget_guard'))`); err != nil {
		t.Fatal(err)
	}
	var bytes, rows int64
	for _, table := range tables {
		var b, n int64
		if err := db.QueryRow(`SELECT COALESCE(sum(ffuuzz_payload_size(to_jsonb(r))),0),count(*) FROM `+pq.QuoteIdentifier(table)+` r`).Scan(&b, &n); err != nil {
			t.Fatal(err)
		}
		bytes += b
		rows += n
	}
	var controlBytes, controlRows int64
	if err := db.QueryRow(`SELECT COALESCE(sum(octet_length(config::text)+4608),0),count(*) FROM browser_capture_sessions`).Scan(&controlBytes, &controlRows); err != nil {
		t.Fatal(err)
	}
	if bytes != q.dataBytes || rows != q.dataRows || controlBytes != q.controlBytes || controlRows != q.controlRows {
		t.Fatalf("browser quota drift: stored=%+v actual data=%d/%d control=%d/%d", q, bytes, rows, controlBytes, controlRows)
	}
	return q
}

func TestLiveBrowserCaptureAtomicIndependentProvenanceAndRetries(t *testing.T) {
	f := browserCaptureDatabase(t)
	store, ctx := f.db.NewBrowserCaptureStore(), context.Background()
	session, record := browserCaptureFixture(), browserRecordingFixture()
	created, inserted, err := store.Create(ctx, session)
	if err != nil || !inserted || created.ID != session.ID {
		t.Fatal(created, inserted, err)
	}
	before := browserCaptureQuota(t, f.admin)
	if again, inserted, err := store.Create(ctx, session); err != nil || inserted || again.ID != session.ID || !again.CreatedAt.Equal(created.CreatedAt) {
		t.Fatal("creation retry replaced its identity", again, inserted, err)
	}
	if q := browserCaptureQuota(t, f.admin); q != before {
		t.Fatal("creation retry charged quota twice", q, before)
	}
	// Rejecting membership must roll back the recording and its exchange.
	if err := store.Append(ctx, uuid.NewString(), record); err == nil {
		t.Fatal("missing session accepted")
	}
	var count int
	if err := f.admin.Get(&count, `SELECT count(*) FROM recordings WHERE id=$1`, record.ID); err != nil || count != 0 {
		t.Fatal("orphan recording committed", count, err)
	}
	if q := browserCaptureQuota(t, f.admin); q != before {
		t.Fatal("failed capture consumed quota", q, before)
	}
	// A two-row allowance admits traffic, then rejects its third membership row.
	if _, err := f.admin.Exec(`UPDATE storage_budget SET max_rows=used_rows+2`); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(ctx, session.ID, record); !errors.Is(err, model.ErrStorageLimit) {
		t.Fatal("membership capacity did not reject the atomic capture", err)
	}
	if err := f.admin.Get(&count, `SELECT count(*) FROM recordings WHERE id=$1`, record.ID); err != nil || count != 0 {
		t.Fatal("membership quota failure left orphan traffic", count, err)
	}
	if q := browserCaptureQuota(t, f.admin); q != before {
		t.Fatal("membership rollback leaked quota", q, before)
	}
	if _, err := f.admin.Exec(`UPDATE storage_budget SET max_rows=1000000`); err != nil {
		t.Fatal(err)
	}

	// An ordinary endpoint basket and two manual captures remain separate.
	basket := record
	basket.ID = ""
	basket.Entries = []model.Exchange{{RequestID: uuid.NewString(), StartedAt: record.CreatedAt, Request: model.RequestData{Method: "GET", Path: "/same"}, Response: model.ResponseData{Status: 200}}}
	basketID, _, err := f.db.NewRecordingStore(zerolog.Nop()).FindOrAppend(ctx, basket)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := store.Append(ctx, session.ID, record); err != nil {
			t.Fatal(err)
		}
	}
	second := record
	second.ID = uuid.NewString()
	second.Entries = []model.Exchange{model.CloneExchange(record.Entries[0])}
	second.Entries[0].RequestID = uuid.NewString()
	if err := store.Append(ctx, session.ID, second); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{record.ID, second.ID} {
		var kind, source string
		var appendable bool
		var entries int
		if err := f.admin.QueryRow(`SELECT kind,source,appendable,entry_count FROM recordings WHERE id=$1`, id).Scan(&kind, &source, &appendable, &entries); err != nil || kind != "independent" || source != "proxy" || appendable || entries != 1 {
			t.Fatal("manual capture became a basket/scenario", kind, source, appendable, entries, err)
		}
	}
	if err := f.admin.Get(&count, `SELECT count(*) FROM exchanges WHERE recording_id=$1`, basketID); err != nil || count != 1 {
		t.Fatal("manual captures appended to existing basket", count, err)
	}
	saved, err := f.db.NewRecordingStore(zerolog.Nop()).GetByID(ctx, record.ID, true, 0)
	if err != nil || saved == nil || !reflect.DeepEqual(saved.Entries[0].Request, record.Entries[0].Request) || !reflect.DeepEqual(saved.Entries[0].Response, record.Entries[0].Response) {
		t.Fatal("capture changed wire bytes or ordering", saved, err)
	}
	origin := endpoint.Origin{Scheme: record.Target.Scheme, Host: record.Target.Host, Port: record.Target.Port}
	if _, err := f.db.NewRecordingStore(zerolog.Nop()).MergeRecordings(ctx, origin, []string{"/same"}, "/{_}"); err != nil {
		t.Fatal(err)
	}
	if err := f.admin.Get(&count, `SELECT count(*) FROM recordings WHERE id IN ($1,$2) AND target_path='/same' AND entry_count=1`, record.ID, second.ID); err != nil || count != 2 {
		t.Fatal("catalogue merge rewrote manual capture identities", count, err)
	}
	// A stale progress snapshot cannot hide committed membership.
	if err := store.Update(ctx, session.ID, session.BrowserCaptureProgress); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ctx, session.ID)
	if err != nil || got.Stats.Saved != 2 {
		t.Fatal("stale progress lost provenance", got, err)
	}
	if err := store.Append(ctx, browserCaptureFixture().ID, record); err == nil {
		t.Fatal("capture was attached to another session")
	}
	browserCaptureQuota(t, f.admin)
}

func TestLiveBrowserCaptureRecoveryPagingAndTombstones(t *testing.T) {
	f := browserCaptureDatabase(t)
	store, ctx := f.db.NewBrowserCaptureStore(), context.Background()
	session := browserCaptureFixture()
	session.Stats.InFlight, session.Stats.Attempted = 1, 3
	if _, _, err := store.Create(ctx, session); err != nil {
		t.Fatal(err)
	}
	var ids []string
	recordings := map[string]model.RecordingSession{}
	for range 3 {
		record := browserRecordingFixture()
		record.CreatedAt = session.CreatedAt
		if err := store.Append(ctx, session.ID, record); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, record.ID)
		recordings[record.ID] = record
	}
	sort.Strings(ids)
	for offset := 0; offset < 3; offset++ {
		page, err := store.Recordings(ctx, session.ID, 1, offset)
		if err != nil || len(page.Items) != 1 || page.Items[0].ID != ids[offset] || page.Items[0].RecordingID == nil || *page.Items[0].RecordingID != ids[offset] || page.HasMore != (offset < 2) {
			t.Fatal("membership pagination skipped or repeated a capture", offset, page, err)
		}
		item := page.Items[0]
		if item.Method != "POST" || item.Path != "/a%2Fb" || item.Origin != "https://browser.test:443" || item.ResponseStatus != 201 || item.BodyTruncated {
			t.Fatal("provenance summary lost its captured method, URL or status", item)
		}
		if raw := string(browserCaptureJSON(t, item)); strings.Contains(raw, "X-Order") || strings.Contains(raw, "AP8=") || strings.Contains(raw, "x=a+b") {
			t.Fatal("provenance summary disclosed headers, bodies or query values", raw)
		}
	}
	page, err := store.Recordings(ctx, session.ID, 1, 3)
	if err != nil || len(page.Items) != 0 || page.Items == nil || page.HasMore {
		t.Fatal("empty provenance page lost its envelope", page, err)
	}
	// New connections recover the existing session; they never adopt its process.
	reopened, err := sqlx.Connect("postgres", f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	recovered := NewBrowserCaptureStore(reopened)
	for range 2 {
		if err := recovered.Recover(ctx); err != nil {
			t.Fatal(err)
		}
	}
	got, err := recovered.Get(ctx, session.ID)
	if err != nil || got.Status != "interrupted" || !got.Partial || got.Reason != "SERVER_RESTARTED" || got.CompletedAt == nil || got.Stats.Saved != 3 || got.Stats.Attempted != 3 || got.Stats.InFlight != 0 || got.ProcessExited || got.ProfileRemoved {
		t.Fatal("restart fabricated completion or lost captures", got, err)
	}
	if err := recovered.Append(ctx, session.ID, browserRecordingFixture()); err == nil {
		t.Fatal("recovery reopened capture admission")
	}
	if deleted, err := f.db.NewRecordingStore(zerolog.Nop()).Delete(ctx, ids[0]); err != nil || !deleted {
		t.Fatal(deleted, err)
	}
	page, err = recovered.Recordings(ctx, session.ID, 1, 0)
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != ids[0] || page.Items[0].RecordingID != nil {
		t.Fatal("recording deletion erased provenance", page, err)
	}
	got, err = recovered.Get(ctx, session.ID)
	if err != nil || got.Stats.Saved != 3 {
		t.Fatal("tombstone rewrote historical saved count", got, err)
	}
	beforeRetry := browserCaptureQuota(t, f.admin)
	if err := recovered.Append(ctx, session.ID, recordings[ids[0]]); err != nil {
		t.Fatal("tombstone did not reconcile an acknowledged capture", err)
	}
	if saved, err := f.db.NewRecordingStore(zerolog.Nop()).GetByID(ctx, ids[0], false, 0); err != nil || saved != nil {
		t.Fatal("retry resurrected an explicitly deleted recording", saved, err)
	}
	if after := browserCaptureQuota(t, f.admin); after != beforeRetry {
		t.Fatal("tombstone retry changed quota", beforeRetry, after)
	}
}

func TestLiveBrowserCapturePrepaidFinalizationBypassesFullLockedEvidence(t *testing.T) {
	f := browserCaptureDatabase(t)
	store, ctx := f.db.NewBrowserCaptureStore(), context.Background()
	session, other := browserCaptureFixture(), browserCaptureFixture()
	for _, s := range []model.BrowserCaptureSession{session, other} {
		if _, _, err := store.Create(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	record := browserRecordingFixture()
	if err := store.Append(ctx, session.ID, record); err != nil {
		t.Fatal(err)
	}
	before := browserCaptureQuota(t, f.admin)
	if _, err := f.admin.Exec(`UPDATE storage_budget SET max_bytes=GREATEST(used_bytes,1),max_rows=GREATEST(used_rows,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.admin.Exec(`UPDATE control_budget SET max_bytes=GREATEST(used_bytes,1),max_rows=GREATEST(used_rows,1)`); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(ctx, session.ID, browserRecordingFixture()); !errors.Is(err, model.ErrStorageLimit) {
		t.Fatal("evidence quota was bypassed", err)
	}
	if _, _, err := store.Create(ctx, browserCaptureFixture()); !errors.Is(err, model.ErrStorageLimit) {
		t.Fatal("unreserved control row was admitted", err)
	}
	if retried, created, err := store.Create(ctx, session); err != nil || created || retried.ID != session.ID {
		t.Fatal("full control quota prevented reconciliation of an accepted session", retried, created, err)
	}
	if err := store.Append(ctx, session.ID, record); err != nil {
		t.Fatal("full evidence quota prevented capture reconciliation", err)
	}
	lock, err := f.admin.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback() }()
	for _, table := range []string{"storage_budget", "control_budget"} {
		if _, err := lock.Exec(`SELECT id FROM ` + table + ` FOR UPDATE`); err != nil {
			t.Fatal(err)
		}
	}
	// The data pool's only slot is unavailable as well as its quota row.
	data, err := f.db.DB.Connx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = data.Close() }()
	ended := time.Now().UTC()
	progress := session.BrowserCaptureProgress
	progress.Status, progress.CompletedAt = "completed", &ended
	progress.ProcessExited, progress.ProfileRemoved = true, true
	progress.Stats.Attempted, progress.Stats.Saved, progress.Stats.Failed = 2, 1, 1
	progress.Partial, progress.Reason = true, "STORAGE_LIMIT"
	for range 2 {
		bounded, cancel := context.WithTimeout(ctx, time.Second)
		updateErr := store.Update(bounded, session.ID, progress)
		cancel()
		if updateErr != nil {
			t.Fatal("finalization/retry waited for evidence capacity", updateErr)
		}
	}
	bounded, cancel := context.WithTimeout(ctx, time.Second)
	recoverErr := store.Recover(bounded)
	cancel()
	if recoverErr != nil {
		t.Fatal("restart settlement waited for evidence capacity", recoverErr)
	}
	_ = data.Close()
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ctx, session.ID)
	if err != nil || got.Status != "completed" || got.CompletedAt == nil || got.Stats.Saved != 1 || !got.ProcessExited || !got.ProfileRemoved || got.Reason != "STORAGE_LIMIT" {
		t.Fatal("prepaid final state was lost", got, err)
	}
	interrupted, err := store.Get(ctx, other.ID)
	if err != nil || interrupted.Status != "interrupted" {
		t.Fatal("recovery did not use the reserved lane", interrupted, err)
	}
	if after := browserCaptureQuota(t, f.admin); after != before {
		t.Fatal("prepaid settlement changed quota accounting", before, after)
	}
}

func TestLiveBrowserCaptureQuotaChargesDeletionAndMigrationRoundTrip(t *testing.T) {
	f := browserCaptureDatabase(t)
	store, ctx := f.db.NewBrowserCaptureStore(), context.Background()
	initial := browserCaptureQuota(t, f.admin)
	session, record := browserCaptureFixture(), browserRecordingFixture()
	if _, _, err := store.Create(ctx, session); err != nil {
		t.Fatal(err)
	}
	afterCreate := browserCaptureQuota(t, f.admin)
	var charge int64
	if err := f.admin.Get(&charge, `SELECT octet_length(config::text)+4608 FROM browser_capture_sessions WHERE id=$1`, session.ID); err != nil {
		t.Fatal(err)
	}
	if afterCreate.dataBytes != initial.dataBytes || afterCreate.dataRows != initial.dataRows || afterCreate.controlBytes-initial.controlBytes != charge || afterCreate.controlRows-initial.controlRows != 1 {
		t.Fatal("session reserve used the wrong budget", initial, afterCreate, charge)
	}
	if err := store.Append(ctx, session.ID, record); err != nil {
		t.Fatal(err)
	}
	afterCapture := browserCaptureQuota(t, f.admin)
	if afterCapture.dataRows-afterCreate.dataRows != 3 || afterCapture.controlBytes != afterCreate.controlBytes {
		t.Fatal("recording, exchange and membership were not charged exactly once", afterCreate, afterCapture)
	}
	if _, err := f.admin.Exec(`DELETE FROM browser_capture_sessions WHERE id=$1`, session.ID); err != nil {
		t.Fatal(err)
	}
	afterDelete := browserCaptureQuota(t, f.admin)
	if afterDelete.controlBytes != initial.controlBytes || afterDelete.controlRows != initial.controlRows || afterDelete.dataRows != initial.dataRows+2 {
		t.Fatal("session deletion leaked reserve or deleted captured traffic", initial, afterDelete)
	}
	if _, err := f.admin.Exec(`DELETE FROM recordings WHERE id=$1`, record.ID); err != nil {
		t.Fatal(err)
	}
	if q := browserCaptureQuota(t, f.admin); q != initial {
		t.Fatal("exact deletion did not restore budgets", initial, q)
	}
	if _, _, err := store.Create(ctx, browserCaptureFixture()); err != nil {
		t.Fatal(err)
	}
	for _, version := range []uint{49, 51} {
		browserCaptureMigrate(t, f.dsn, version)
		var got uint
		var dirty bool
		if err := f.admin.QueryRow(`SELECT version,dirty FROM schema_migrations`).Scan(&got, &dirty); err != nil || got != version || dirty {
			t.Fatal("browser migration ledger diverged from its DDL", got, dirty, err)
		}
	}
	if q := browserCaptureQuota(t, f.admin); q != initial {
		t.Fatal("migration rollback leaked prepaid control capacity", initial, q)
	}
}

func browserCaptureJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

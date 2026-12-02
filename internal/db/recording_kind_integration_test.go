package db

import (
	"context"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"
	"testing"
	"time"
)

// Migration classifies only unambiguous single exchanges and preserves old bytes.
func TestLiveRecordingKindMigrationPreservesLegacyTraffic(t *testing.T) {
	dsn := migrationFixture(t, 32)
	raw, err := sqlx.Connect("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	ids := []string{uuid.NewString(), uuid.NewString()}
	for i, id := range ids {
		if _, err = raw.Exec(`INSERT INTO recordings(id,created_at,target_scheme,target_host,target_port,target_path,entry_count) VALUES($1,now(),'http','kind.test',80,$2,$3)`, id, "/"+id, i+1); err != nil {
			t.Fatal(err)
		}
		for j := 0; j <= i; j++ {
			if _, err = raw.Exec(`INSERT INTO exchanges(recording_id,request_id,started_at,duration_ms,req_method,req_path,req_body_b64,resp_status,seq_order) VALUES($1,$2,now(),1,'POST','/token%2Fkeep','YWJj',200,$3)`, id, uuid.NewString(), j); err != nil {
				t.Fatal(err)
			}
		}
	}
	d, err := Open(dsn, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	store := d.NewRecordingStore(zerolog.Nop())
	for i, id := range ids {
		session, err := store.GetByID(context.Background(), id, true, 0)
		if err != nil {
			t.Fatal(err)
		}
		want := model.RecordingIndependent
		if i == 1 {
			want = model.RecordingUnclassified
		}
		if session.Kind != want || session.Source != "legacy" || len(session.Entries) != i+1 {
			t.Fatal(session)
		}
		for _, ex := range session.Entries {
			if ex.Request.Path != "/token%2Fkeep" || ex.Request.BodyB64 != "YWJj" {
				t.Fatal("capture changed", ex)
			}
		}
	}
	// Fixed metadata additions must be reflected in the strict logical byte budget.
	var used, actual int64
	if err := d.DB.Get(&used, `SELECT used_bytes FROM storage_budget WHERE id`); err != nil {
		t.Fatal(err)
	}
	if err := d.DB.Get(&actual, `SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(r))),0) FROM recordings r`); err != nil {
		t.Fatal(err)
	}
	var exchangeBytes int64
	if err := d.DB.Get(&exchangeBytes, `SELECT COALESCE(SUM(ffuuzz_payload_size(to_jsonb(e))),0) FROM exchanges e`); err != nil {
		t.Fatal(err)
	}
	if used != actual+exchangeBytes {
		t.Fatal("migration corrupted quota accounting", used, actual, exchangeBytes)
	}
}

// Imported scenarios at one endpoint remain distinct; explicit user choice seals a bucket.
func TestLiveRecordingKindsNeverAppendIndependentCapturesToScenarios(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	store := d.NewRecordingStore(zerolog.Nop())
	host := uuid.NewString() + ".kind.invalid"
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM recordings WHERE target_host=$1`, host) })
	session := model.RecordingSession{ID: uuid.NewString(), SchemaVersion: 1, Kind: model.RecordingScenario, Source: "json", CreatedAt: time.Now(), Target: model.TargetInfo{Scheme: "http", Host: host, Port: 80, Path: "/cart"}, Entries: []model.Exchange{
		{RequestID: "login", Request: model.RequestData{Method: "POST", Path: "/login"}},
		{RequestID: "cart", Request: model.RequestData{Method: "POST", Path: "/cart"}},
	}}
	if _, err := store.Upsert(ctx, session); err != nil {
		t.Fatal(err)
	}
	second := session
	second.ID = uuid.NewString()
	if _, err := store.Upsert(ctx, second); err != nil {
		t.Fatal("two explicit scenarios cannot coexist", err)
	}
	capture := session
	capture.Entries = capture.Entries[1:]
	bucket, created, err := store.FindOrAppend(ctx, capture)
	if err != nil || !created || bucket == session.ID {
		t.Fatal(bucket, created, err)
	}
	if _, err := store.SetKind(ctx, bucket, model.RecordingScenario); err != nil {
		t.Fatal(err)
	}
	next, created, err := store.FindOrAppend(ctx, capture)
	if err != nil || !created || next == bucket {
		t.Fatal("classified bucket still receives proxy traffic", next, created, err)
	}
	for _, id := range []string{session.ID, second.ID, bucket} {
		got, err := store.GetByID(ctx, id, true, 0)
		if err != nil {
			t.Fatal(err)
		}
		want := 2
		if id == bucket {
			want = 1
		}
		if got.Kind != model.RecordingScenario || len(got.Entries) != want {
			t.Fatal(got)
		}
	}
	// Crawl auth prefixes are explicit scenarios, not append operations on a bucket.
	session.ID = uuid.NewString()
	job := model.CrawlJob{ID: uuid.NewString(), Status: model.CrawlRunning, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := NewCrawlStore(d.DB).Create(ctx, job); err != nil {
		t.Fatal(err)
	}
	crawlID, err := store.AppendCrawlSession(ctx, job.ID, session)
	if err != nil || crawlID != session.ID {
		t.Fatal(crawlID, err)
	}
	if _, err := store.AppendCrawlSession(ctx, job.ID, session); err != nil {
		t.Fatal(err)
	}
	got, err := store.GetByID(ctx, crawlID, true, 0)
	if err != nil || len(got.Entries) != 2 || got.Source != "crawl" {
		t.Fatal("crawl duplicated its prefix", got, err)
	}
}

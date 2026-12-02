package db

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

func performanceDatabase(tb testing.TB) *Database {
	tb.Helper()
	dsn := os.Getenv("FFUUZZ_FIX_TEST_DSN")
	if dsn == "" {
		if os.Getenv("FFUUZZ_REQUIRE_DB_TESTS") == "1" {
			tb.Fatal("FFUUZZ_FIX_TEST_DSN is required when FFUUZZ_REQUIRE_DB_TESTS=1")
		}
		tb.Skip("disposable local acceptance DB required")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/ffuuzz_fixes_acceptance" {
		tb.Fatal("dedicated local acceptance database required")
	}
	d, err := Open(dsn, zerolog.Nop())
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = d.Close() })
	return d
}

func BenchmarkCorpusLoad(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			d := performanceDatabase(b)
			ctx := context.Background()
			id := uuid.NewString()
			host := id + ".benchmark.invalid"
			_, err := d.DB.ExecContext(ctx, `INSERT INTO recordings(id,schema_version,created_at,target_scheme,target_host,target_port,target_path,entry_count) SELECT gen_random_uuid(),1,now(),'http',$1,80,'/endpoint-'||n,1 FROM generate_series(1,$2) n`, host, n)
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				_, _ = d.DB.ExecContext(context.Background(), `DELETE FROM campaign_recordings WHERE campaign_id=$1`, id)
				_, _ = d.DB.ExecContext(context.Background(), `DELETE FROM campaigns WHERE id=$1`, id)
				_, _ = d.DB.ExecContext(context.Background(), `DELETE FROM recordings WHERE target_host=$1`, host)
			})
			_, err = d.DB.ExecContext(ctx, `INSERT INTO exchanges(recording_id,request_id,started_at,duration_ms,req_method,req_path,req_headers,req_schema_hints,req_body_b64,resp_status,resp_headers,resp_body_b64,seq_order) SELECT id,id::text,now(),2,'POST',target_path,'{"Content-Type":["application/json"]}'::jsonb,'{"request_body":{"type":"object"}}'::jsonb,'eyJpZCI6MX0=',200,'{}'::jsonb,'e30=',0 FROM recordings WHERE target_host=$1`, host)
			if err != nil {
				b.Fatal(err)
			}
			_, err = d.DB.ExecContext(ctx, `INSERT INTO campaigns(id,name) VALUES($1,'corpus benchmark')`, id)
			if err != nil {
				b.Fatal(err)
			}
			_, err = d.DB.ExecContext(ctx, `INSERT INTO campaign_recordings(campaign_id,recording_id) SELECT $1,id FROM recordings WHERE target_host=$2`, id, host)
			if err != nil {
				b.Fatal(err)
			}
			mgr := corpus.NewManager(NewRecordingStore(d.DB, zerolog.Nop()), zerolog.Nop())
			ids, err := NewCampaignStore(d.DB, zerolog.Nop()).GetByID(ctx, id)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				seeds, err := mgr.OpenSource(ctx, ids.RecordingIDs, nil)
				if err != nil {
					b.Fatal(err)
				}
				if len(seeds.Index()) != n {
					b.Fatalf("seeds %d", len(seeds.Index()))
				}
				first, release, err := seeds.Borrow(ctx, 0)
				if err != nil {
					b.Fatal(err)
				}
				if len(first.Entries) != 1 || first.Entries[0].Request.BodyB64 != "eyJpZCI6MX0=" {
					b.Fatal("corpus changed")
				}
				release()
				if err := seeds.Close(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkExchangeImport(b *testing.B) {
	d := performanceDatabase(b)
	store := NewRecordingStore(d.DB, zerolog.Nop())
	ctx := context.Background()
	host := uuid.NewString() + ".import-benchmark.invalid"
	entries := make([]model.Exchange, 1000)
	for i := range entries {
		entries[i] = model.Exchange{RequestID: fmt.Sprint(i), StartedAt: time.Now(), Request: model.RequestData{Method: "POST", Path: "/items", BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"id":9007199254740993}`))}, Response: model.ResponseData{Status: 201}}
	}
	b.Cleanup(func() {
		_, _ = d.DB.ExecContext(context.Background(), `DELETE FROM recordings WHERE target_host=$1`, host)
	})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sess := model.RecordingSession{ID: uuid.NewString(), SchemaVersion: 1, CreatedAt: time.Now(), Target: model.TargetInfo{Scheme: "http", Host: host, Port: 80, Path: fmt.Sprintf("/%d", i)}, Entries: entries}
		if _, err := store.Upsert(ctx, sess); err != nil {
			b.Fatal(err)
		}
	}
}

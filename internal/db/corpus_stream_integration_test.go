package db

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

func TestLiveStreamedCorpusSnapshotAtScale(t *testing.T) {
	for _, count := range []int{1000, 10000} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			d := performanceDatabase(t)
			// Fixture work must not consume the streaming or lazy-read budget.
			setupStarted := time.Now()
			setupCtx, cancelSetup := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancelSetup()
			host := uuid.NewString() + ".stream.invalid"
			t.Cleanup(func() {
				_, _ = d.DB.ExecContext(context.Background(), `DELETE FROM recordings WHERE target_host=$1`, host)
			})
			_, err := d.DB.ExecContext(setupCtx, `INSERT INTO recordings(id,schema_version,created_at,target_scheme,target_host,target_port,target_path,entry_count) SELECT gen_random_uuid(),1,now(),'http',$1,80,'/item-'||n,1 FROM generate_series(1,$2) n`, host, count)
			if err != nil {
				t.Fatal(err)
			}
			_, err = d.DB.ExecContext(setupCtx, `INSERT INTO exchanges(recording_id,request_id,started_at,duration_ms,req_method,req_path,req_headers,req_schema_hints,req_body_b64,resp_status,resp_headers,resp_body_b64,seq_order) SELECT id,id::text,now(),2,'POST',target_path,'{"Content-Type":["application/json"],"X-Multi":["a","b"]}'::jsonb,'[{"name":"q","location":"query","type":"string"}]'::jsonb,repeat('A',4096),200,'{}'::jsonb,'e30=',0 FROM recordings WHERE target_host=$1`, host)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			if err := d.DB.SelectContext(setupCtx, &ids, `SELECT id FROM recordings WHERE target_host=$1 ORDER BY target_path DESC`, host); err != nil {
				t.Fatal(err)
			}
			// Include an empty recording, a missing ID and a duplicate across batches.
			empty := uuid.NewString()
			if _, err := d.DB.ExecContext(setupCtx, `INSERT INTO recordings(id,schema_version,created_at,target_scheme,target_host,target_port,target_path,entry_count) VALUES($1,1,now(),'http',$2,80,'/empty',0)`, empty, host); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, empty, uuid.NewString(), ids[0])
			store := NewRecordingStore(d.DB, zerolog.Nop())
			limits := model.DefaultStorageLimits()
			limits.CorpusCacheBytes = 32 << 10
			full, err := store.readCorpusReference(setupCtx, ids, limits)
			if err != nil {
				t.Fatal(err)
			}
			cancelSetup()
			setupElapsed := time.Since(setupStarted)
			streamStarted := time.Now()
			streamCtx, cancelStream := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancelStream()
			s, err := corpus.NewSnapshot(limits)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			seen := 0
			if err := store.VisitCorpusWithin(streamCtx, ids, limits, func(session model.RecordingSession) error {
				if seen >= len(full) || !reflect.DeepEqual(session, full[seen]) {
					return fmt.Errorf("stream differs at recording %d", seen)
				}
				seen++
				return s.Append(streamCtx, session)
			}); err != nil {
				t.Fatal(err)
			}
			s.Seal()
			cancelStream()
			streamElapsed := time.Since(streamStarted)
			if seen != count+2 || len(s.Index()) != seen {
				t.Fatal("missing sessions", seen)
			}
			// A completed source must not retain a transaction/connection. Delete
			// the DB seeds; subsequent lazy reads still use the captured snapshot.
			if d.DB.Stats().InUse != 0 {
				t.Fatal("corpus pinned a DB connection")
			}
			verifyStarted := time.Now()
			verifyCtx, cancelVerify := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancelVerify()
			if _, err := d.DB.ExecContext(verifyCtx, `DELETE FROM recordings WHERE target_host=$1`, host); err != nil {
				t.Fatal(err)
			}
			for i := range seen {
				got, release, err := s.Borrow(verifyCtx, i)
				if err != nil {
					t.Fatal(err)
				}
				// JSON is the recording/artifact contract. DB time.Time location
				// objects and omitted empty maps can differ after decoding while
				// representing identical timestamps and HTTP data.
				actual, _ := json.Marshal(got)
				expected, _ := json.Marshal(full[i])
				if string(actual) != string(expected) {
					t.Fatalf("lazy read differs at %d", i)
				}
				release()
			}
			st := s.Stats()
			if st.PeakCachedBytes > limits.CorpusCacheBytes || st.Loads != int64(seen) {
				t.Fatal(st)
			}
			t.Logf("sessions=%d snapshot_bytes=%d peak_cache_bytes=%d setup=%s stream=%s verify=%s", seen, st.SnapshotBytes, st.PeakCachedBytes, setupElapsed, streamElapsed, time.Since(verifyStarted))
		})
	}
}

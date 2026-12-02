package db

import (
	"context"
	"fmt"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

func TestLiveBatchCorpusAndAtomicExchangeCopy(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	store := NewRecordingStore(d.DB, zerolog.Nop())
	host := uuid.NewString() + ".batch.invalid"
	t.Cleanup(func() {
		_, _ = d.DB.ExecContext(context.Background(), `DELETE FROM recordings WHERE target_host=$1`, host)
	})
	ids := make([]string, 258)
	for i := range ids {
		id := uuid.NewString()
		ids[i] = id
		entries := make([]model.Exchange, 16)
		for j := range entries {
			entries[j] = model.Exchange{RequestID: fmt.Sprint(j), StartedAt: time.Now(), Request: model.RequestData{Method: "POST", Path: fmt.Sprint(i), Headers: map[string][]string{"X-Multi": {"a", "b"}}, BodyB64: "AAECAw=="}, Response: model.ResponseData{Status: 200 + j}}
		}
		s := model.RecordingSession{ID: id, SchemaVersion: 1, CreatedAt: time.Now(), Target: model.TargetInfo{Scheme: "http", Host: host, Port: 80, Path: fmt.Sprint(i)}, Entries: entries}
		if _, err := store.Upsert(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	// Reverse caller order, cross the 256-record boundary, and omit a missing ID.
	for i, j := 0, len(ids)-1; i < j; i, j = i+1, j-1 {
		ids[i], ids[j] = ids[j], ids[i]
	}
	got, err := store.readCorpusReference(ctx, append(ids, uuid.NewString()), model.DefaultStorageLimits())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(ids) {
		t.Fatal(len(got))
	}
	for i, s := range got {
		if s.ID != ids[i] || len(s.Entries) != 16 {
			t.Fatal("order/count changed")
		}
		for j, e := range s.Entries {
			if e.RequestID != fmt.Sprint(j) || e.Request.BodyB64 != "AAECAw==" || len(e.Request.Headers["X-Multi"]) != 2 || e.Response.Status != 200+j {
				t.Fatal("exchange data changed")
			}
		}
	}
	broken := model.RecordingSession{ID: uuid.NewString(), SchemaVersion: 1, CreatedAt: time.Now(), Target: model.TargetInfo{Scheme: "http", Host: host, Port: 80, Path: "/broken"}, Entries: got[0].Entries}
	broken.Entries[15].DurationMs = 1 << 40 // PostgreSQL integer rejects this row.
	if _, err := store.Upsert(ctx, broken); err == nil {
		t.Fatal("bad copy accepted")
	}
	if s, err := store.GetByID(ctx, broken.ID, true, 0); err != nil || s != nil {
		t.Fatalf("partial recording published: %v %v", s, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.readCorpusReference(cancelled, ids, model.DefaultStorageLimits()); err == nil {
		t.Fatal("cancelled load succeeded")
	}
}

// Concurrent retries of the same import must commit one complete recording.
func TestLiveConcurrentRecordingImportIsIdempotent(t *testing.T) {
	d := performanceDatabase(t)
	store := NewRecordingStore(d.DB, zerolog.Nop())
	id := uuid.NewString()
	session := model.RecordingSession{ID: id, SchemaVersion: 1, CreatedAt: time.Now(), Target: model.TargetInfo{Scheme: "http", Host: "concurrent.invalid", Port: 80, Path: "/"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now(), Request: model.RequestData{Method: "GET", Path: "/"}, Response: model.ResponseData{Status: 200}}}}
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM recordings WHERE id=$1`, id) })
	type result struct {
		inserted bool
		err      error
	}
	results := make(chan result, 16)
	start := make(chan struct{})
	for range 16 {
		go func() {
			<-start
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			inserted, err := store.Upsert(ctx, session)
			results <- result{inserted, err}
		}()
	}
	close(start)
	insertions := 0
	for range 16 {
		r := <-results
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.inserted {
			insertions++
		}
	}
	if insertions != 1 {
		t.Fatal("idempotency winners", insertions)
	}
	saved, err := store.GetByID(context.Background(), id, true, 0)
	if err != nil || saved == nil || len(saved.Entries) != 1 || saved.Entries[0].RequestID != session.Entries[0].RequestID {
		t.Fatal("partial or duplicated imported corpus", saved, err)
	}
}

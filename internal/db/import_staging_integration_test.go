package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

func largeImportFixture() model.RecordingSession {
	entries := make([]model.Exchange, 32)
	for i := range entries {
		entries[i] = model.Exchange{RequestID: fmt.Sprint(i), StartedAt: time.Now().UTC().Truncate(time.Microsecond), DurationMs: int64(i), Request: model.RequestData{Method: "POST", Path: "/a%2Fb", Query: "raw=%25", Headers: map[string][]string{"X-Test": {"first\n\t\\雪", "second"}}, SchemaHints: []model.ParameterHint{{Name: "field", Location: "body", Type: "string"}}, BodyB64: strings.Repeat("c3ludGhldGlj", 1000), BodyTruncated: i%2 == 0}, Response: model.ResponseData{Status: 200 + i, Headers: map[string][]string{"X-Reply": {"one", "two"}}, BodyB64: "AAECAw==", BodyTruncated: i%2 != 0}}
	}
	return model.ImportedRecording(model.RecordingSession{ID: uuid.NewString(), SchemaVersion: 1, CreatedAt: time.Now().UTC().Truncate(time.Microsecond), Target: model.TargetInfo{Scheme: "http", Host: "staged-import.invalid", Port: 80, Path: "/fixture"}, Entries: entries})
}

// An independent lock blocks publication, while the real COPY still finishes preparation.
func TestLiveImportedExchangesPrepareWithoutQuotaLock(t *testing.T) {
	d := performanceDatabase(t)
	session := largeImportFixture()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	locked, err := d.DB.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locked.Rollback() }()
	if _, err := locked.ExecContext(ctx, `SELECT id FROM storage_budget WHERE id FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	prepared, err := d.DB.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = prepared.Rollback() }()
	if err := prepareImportedExchanges(ctx, prepared, session); err != nil {
		t.Fatal("staging took the retained quota lock", err)
	}
	var count int
	if err := prepared.GetContext(ctx, &count, `SELECT count(*) FROM pg_temp.ffuuzz_prepared_exchanges`); err != nil || count != len(session.Entries) {
		t.Fatal("COPY did not complete before publication", count, err)
	}
	if err := d.DB.GetContext(ctx, &count, `SELECT count(*) FROM recordings WHERE id=$1`, session.ID); err != nil || count != 0 {
		t.Fatal("preparation published a recording", count, err)
	}
}

// Concurrent large retries commit exactly one recording with the original wire data.
func TestLiveStagedImportConcurrentRetryAndExactPayload(t *testing.T) {
	d := performanceDatabase(t)
	store := NewRecordingStore(d.DB, zerolog.Nop())
	session := largeImportFixture()
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM recordings WHERE id=$1`, session.ID) })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	type result struct {
		inserted bool
		err      error
	}
	done, start := make(chan result, 8), make(chan struct{})
	for range 8 {
		go func() { <-start; inserted, err := store.Upsert(ctx, session); done <- result{inserted, err} }()
	}
	close(start)
	winners := 0
	for range 8 {
		r := <-done
		if r.err != nil {
			t.Error(r.err)
		}
		if r.inserted {
			winners++
		}
	}
	if winners != 1 {
		t.Fatal("wrong number of import winners", winners)
	}
	loaded, err := store.GetByID(ctx, session.ID, true, 0)
	if err != nil || loaded == nil || loaded.EntryCount != len(session.Entries) {
		t.Fatal("staged publication changed exchange values, hints or order", err)
	}
	// PostgreSQL preserves the instant but returns the connection's time zone.
	for i := range loaded.Entries {
		loaded.Entries[i].StartedAt = loaded.Entries[i].StartedAt.UTC()
	}
	// Compare every persisted field, including binary payloads and exchange order.
	want, err := json.Marshal(session.Entries)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(loaded.Entries)
	if err != nil || string(got) != string(want) {
		for i, expected := range session.Entries {
			actual := loaded.Entries[i]
			expected.Request.BodyB64, actual.Request.BodyB64 = "", ""
			left, _ := json.Marshal(expected)
			right, _ := json.Marshal(actual)
			if string(left) != string(right) {
				t.Fatalf("exchange %d differs: expected %s; actual %s", i, left, right)
			}
		}
		t.Fatal("staged publication changed exchange body", err)
	}
	// A malformed retry must skip the existing ID without replacing or re-encoding it.
	session.Entries[0].DurationMs = 1 << 40
	if inserted, err := store.Upsert(ctx, session); err != nil || inserted {
		t.Fatal("idempotent retry attempted a replacement", inserted, err)
	}
}

// Errors before and after parent insertion leave no partial recording or quota charge.
func TestLiveStagedImportRollbackAndQuota(t *testing.T) {
	for _, mode := range []string{"invalid-row", "quota"} {
		t.Run(mode, func(t *testing.T) {
			d := performanceDatabase(t)
			store := NewRecordingStore(d.DB, zerolog.Nop())
			session := largeImportFixture()
			var limit, beforeBytes, beforeRows int64
			if err := d.DB.QueryRow(`SELECT max_rows,used_bytes,used_rows FROM storage_budget WHERE id`).Scan(&limit, &beforeBytes, &beforeRows); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_, _ = d.DB.Exec(`UPDATE storage_budget SET max_rows=$1 WHERE id`, limit)
				_, _ = d.DB.Exec(`DELETE FROM recordings WHERE id=$1`, session.ID)
			})
			if mode == "quota" {
				if _, err := d.DB.Exec(`UPDATE storage_budget SET max_rows=used_rows+$1 WHERE id`, len(session.Entries)); err != nil {
					t.Fatal(err)
				}
			} else {
				session.Entries[len(session.Entries)-1].DurationMs = 1 << 40
			}
			inserted, err := store.Upsert(context.Background(), session)
			if inserted || err == nil || mode == "quota" && !errors.Is(err, model.ErrStorageLimit) {
				t.Fatal("invalid publication was accepted", inserted, err)
			}
			var count int
			if err := d.DB.Get(&count, `SELECT count(*) FROM recordings WHERE id=$1`, session.ID); err != nil || count != 0 {
				t.Fatal("partial recording survived", count, err)
			}
			var afterBytes, afterRows int64
			if err := d.DB.QueryRow(`SELECT used_bytes,used_rows FROM storage_budget WHERE id`).Scan(&afterBytes, &afterRows); err != nil || afterBytes != beforeBytes || afterRows != beforeRows {
				t.Fatal("failed publication changed quota accounting", err)
			}
		})
	}
}

// COPY's escaped JSON must not reject headers that fit the actual logical quota.
func TestLiveStagedImportEscapedHeadersFitQuota(t *testing.T) {
	// Current recording writers require the latest schema, with an isolated quota.
	d, err := Open(migrationFixture(t, 0), zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	store := NewRecordingStore(d.DB, zerolog.Nop())
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=524288 WHERE id`); err != nil {
		t.Fatal(err)
	}
	session := largeImportFixture()
	session.Entries = session.Entries[:1]
	session.Entries[0].Request.BodyB64 = ""
	session.Entries[0].Request.Headers = map[string][]string{"X-HTML": {strings.Repeat("<", 256<<10)}}
	if inserted, err := store.Upsert(context.Background(), session); err != nil || !inserted {
		t.Fatal("JSON escaping was charged as retained traffic", inserted, err)
	}
	assertBatchQuota(t, d)
}

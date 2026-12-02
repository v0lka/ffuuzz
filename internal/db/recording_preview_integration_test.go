package db

import (
	"context"
	"encoding/base64"
	"fmt"
	"testing"
	"time"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// A large endpoint history yields a bounded metadata preview and one seed per exchange.
func TestLiveIndependentCorpusStreamingAndPrivatePreview(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	store := d.NewRecordingStore(zerolog.Nop())
	s := model.RecordingSession{ID: uuid.NewString(), SchemaVersion: 1, CreatedAt: time.Now(), Kind: model.RecordingIndependent, Source: "proxy", Target: model.TargetInfo{Scheme: "http", Host: "bounded.invalid", Port: 80, Path: "/items"}}
	for i := range 32 {
		s.Entries = append(s.Entries, model.Exchange{RequestID: fmt.Sprint(i), Request: model.RequestData{Method: "POST", Path: "/items", Headers: map[string][]string{"Authorization": {"PRIVATE_AUTH"}}, BodyB64: base64.StdEncoding.EncodeToString(make([]byte, 8192))}, Response: model.ResponseData{Status: 200, BodyB64: "cHJpdmF0ZQ=="}})
	}
	if _, err := store.Upsert(ctx, s); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM recordings WHERE id=$1`, s.ID) })
	preview, err := store.Preview(ctx, s.ID, 8)
	if err != nil || len(preview.Entries) != 8 || preview.EntryCount != 32 {
		t.Fatal(preview, err)
	}
	for _, e := range preview.Entries {
		if e.Request.BodyB64 != "" || len(e.Request.Headers) != 0 || e.Response.BodyB64 != "" {
			t.Fatal("private payload was fetched", e)
		}
	}
	seen := 0
	if err := store.VisitCorpusWithin(ctx, []string{s.ID}, model.DefaultStorageLimits(), func(seed model.RecordingSession) error {
		if seed.EntryCount != 1 || len(seed.Entries) != 1 || seed.Entries[0].RequestID != fmt.Sprint(seen) {
			t.Fatal("endpoint basket materialized as a scenario", seed.EntryCount, len(seed.Entries))
		}
		seen++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if seen != 32 {
		t.Fatal("exchanges lost", seen)
	}
	// The streaming port and snapshot semantics agree without a campaign metadata read.
	source, err := corpus.NewManager(store, zerolog.Nop()).OpenSource(ctx, []string{s.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.Close() }()
	if len(source.Index()) != 32 {
		t.Fatal(len(source.Index()))
	}
}

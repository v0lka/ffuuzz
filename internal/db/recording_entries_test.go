package db

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// Real PostgreSQL verifies projection, lookahead, ordering and byte-exact limits.
func TestLiveRecordingEntryPagesBoundBodiesAndCURLSelection(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	store := d.NewRecordingStore(zerolog.Nop())
	body := []byte(strings.Repeat("body", 20000))
	session := model.RecordingSession{ID: uuid.NewString(), SchemaVersion: 1, CreatedAt: time.Now(), Kind: model.RecordingIndependent, Source: "json", Target: model.TargetInfo{Scheme: "http", Host: "page.invalid", Port: 80, Path: "/page"}}
	for i := range 55 {
		session.Entries = append(session.Entries, model.Exchange{RequestID: fmt.Sprint(i), Request: model.RequestData{Method: "POST", Path: "/page", BodyB64: base64.StdEncoding.EncodeToString(body)}, Response: model.ResponseData{Status: 200, BodyB64: base64.StdEncoding.EncodeToString(body)}})
	}
	if _, err := store.Upsert(ctx, session); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM recordings WHERE id=$1`, session.ID) })
	for _, limit := range []int{1, 2, 3, 4, 1024, 65536} {
		entries, more, err := store.ReadEntries(ctx, session.ID, 20, 20, limit)
		if err != nil || !more || len(entries) != 20 {
			t.Fatal(limit, len(entries), more, err)
		}
		for i, entry := range entries {
			request, err := base64.StdEncoding.DecodeString(entry.Request.BodyB64)
			response, respErr := base64.StdEncoding.DecodeString(entry.Response.BodyB64)
			if err != nil || respErr != nil || string(request) != string(body[:limit]) || string(response) != string(body[:limit]) || !entry.Request.BodyTruncated || !entry.Response.BodyTruncated || entry.RequestID != fmt.Sprint(i+20) {
				t.Fatal("incorrect bounded exchange", i, limit)
			}
		}
	}
	entries, more, err := store.ReadEntries(ctx, session.ID, 20, 40, 4)
	if err != nil || more || len(entries) != 15 || entries[14].RequestID != "54" {
		t.Fatal(len(entries), more, err)
	}
	entries, more, err = store.ReadEntries(ctx, session.ID, 20, 100, 4)
	if err != nil || more || len(entries) != 0 {
		t.Fatal(entries, more, err)
	}
	for _, selection := range []struct {
		id    string
		index int
	}{{"", 54}, {"54", -1}} {
		selected, err := store.CURLExchanges(ctx, session.ID, selection.id, selection.index)
		if err != nil || len(selected) != 1 || selected[0].RequestID != "54" || selected[0].Request.BodyB64 != session.Entries[54].Request.BodyB64 || selected[0].Request.BodyTruncated {
			t.Fatal("cURL read a preview or the wrong global index", err)
		}
	}
	// A large header must not defeat the memory bound or silently disappear.
	if _, err := d.DB.Exec(`UPDATE exchanges SET req_headers=jsonb_build_object('large',jsonb_build_array($2::text)) WHERE recording_id=$1 AND seq_order=0`, session.ID, strings.Repeat("x", recordingMetadataBytes+1)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.ReadEntries(ctx, session.ID, 1, 0, 4); !errors.Is(err, model.ErrRecordingReadLimit) {
		t.Fatal("oversized metadata was materialized", err)
	}
}

// An oversized next entry cannot prevent reading a valid current page.
func TestLiveRecordingEntryLookaheadDoesNotRejectCurrentPage(t *testing.T) {
	d := performanceDatabase(t)
	store := d.NewRecordingStore(zerolog.Nop())
	ctx := context.Background()
	session := model.RecordingSession{ID: uuid.NewString(), SchemaVersion: 1, CreatedAt: time.Now(), Kind: model.RecordingIndependent, Source: "json", Target: model.TargetInfo{Scheme: "http", Host: "lookahead.test", Port: 80, Path: "/"}}
	for _, id := range []string{"first", "oversized", "last"} {
		session.Entries = append(session.Entries, model.Exchange{RequestID: id, Request: model.RequestData{Method: "GET", Path: "/"}, Response: model.ResponseData{Status: 200}})
	}
	if _, err := store.Upsert(ctx, session); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM recordings WHERE id=$1`, session.ID) })
	if _, err := d.DB.Exec(`UPDATE exchanges SET req_headers=jsonb_build_object('large',jsonb_build_array($2::text)) WHERE recording_id=$1 AND seq_order=1`, session.ID, strings.Repeat("x", recordingMetadataBytes+1)); err != nil {
		t.Fatal(err)
	}
	entries, more, err := store.ReadEntries(ctx, session.ID, 1, 0, 4)
	if err != nil || !more || len(entries) != 1 || entries[0].RequestID != "first" {
		t.Fatal("lookahead rejected valid page", entries, more, err)
	}
	if _, _, err := store.ReadEntries(ctx, session.ID, 1, 1, 4); !errors.Is(err, model.ErrRecordingReadLimit) {
		t.Fatal("oversized current page accepted", err)
	}
	if _, err := store.CURLExchanges(ctx, session.ID, "", 1); !errors.Is(err, model.ErrRecordingReadLimit) {
		t.Fatal("cURL bypassed metadata bound", err)
	}
	entries, more, err = store.ReadEntries(ctx, session.ID, 1, 2, 4)
	if err != nil || more || len(entries) != 1 || entries[0].RequestID != "last" {
		t.Fatal("page following oversized entry lost", entries, more, err)
	}
}

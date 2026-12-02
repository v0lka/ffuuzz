package db

import (
	"context"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

// List projections bound hostile metadata without rewriting the saved exchange.
func TestLiveBrowserCaptureSummaryBoundsPreserveRecordingDetail(t *testing.T) {
	f := browserCaptureDatabase(t)
	ctx := context.Background()
	store := f.db.NewBrowserCaptureStore()
	session, record := browserCaptureFixture(), browserRecordingFixture()
	record.Entries[0].Request.Method = strings.Repeat("M", 256)
	record.Entries[0].Request.Path = "/" + strings.Repeat("a", 2200)
	if _, _, err := store.Create(ctx, session); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(ctx, session.ID, record); err != nil {
		t.Fatal(err)
	}
	page, err := store.Recordings(ctx, session.ID, 50, 0)
	if err != nil || len(page.Items) != 1 {
		t.Fatal(page, err)
	}
	if len(page.Items[0].Method) != 64 || len(page.Items[0].Path) != 2048 {
		t.Fatal("summary metadata is unbounded", page.Items[0])
	}
	detail, err := NewRecordingStore(f.db.DB, zerolog.Nop()).GetByID(ctx, record.ID, true, 0)
	if err != nil || detail == nil || len(detail.Entries) != 1 {
		t.Fatal(detail, err)
	}
	if detail.Entries[0].Request.Method != record.Entries[0].Request.Method || detail.Entries[0].Request.Path != record.Entries[0].Request.Path {
		t.Fatal("summary bounds rewrote saved input")
	}
}

package db

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
)

// A failed relationship read must not masquerade as a successful empty selection.
func TestCampaignListRejectsRecordingLinkFailure(t *testing.T) {
	for _, status := range []string{"", "RUNNING"} {
		t.Run("status="+status, func(t *testing.T) {
			database, mock := newTestDB(t)
			store := NewCampaignStore(database, zerolog.Nop())
			failure := errors.New("recording relationship read failed")
			// A late read failure must discard an already scanned partial page.
			mock.ExpectQuery("SELECT .+ FROM campaigns").WillReturnRows(
				sqlmock.NewRows([]string{"id", "config", "recording_ids"}).
					AddRow("first", []byte(`{}`), "{rec-1}").
					AddRow("second", []byte(`{}`), "{rec-2}").RowError(1, failure),
			)
			rows, err := store.List(context.Background(), status, 50, 0)
			if !errors.Is(err, failure) || rows != nil {
				t.Fatal("incomplete campaign list escaped as success", rows, err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

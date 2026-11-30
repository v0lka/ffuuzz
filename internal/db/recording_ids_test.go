package db

import (
	"context"
	"database/sql/driver"
	"regexp"
	"slices"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

type recordingIDsArgument []string

func (want recordingIDsArgument) Match(value driver.Value) bool {
	var actual pq.StringArray
	return actual.Scan(value) == nil && slices.Equal(actual, []string(want))
}

// Selection size must not expand the query's number of bind parameters.
func TestRecordingLookupUsesOneArrayBeyondPostgresParameterLimit(t *testing.T) {
	database, mock := newTestDB(t)
	ids := make([]string, 65536)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	mock.ExpectQuery(regexp.QuoteMeta("FROM recordings WHERE id = ANY($1::uuid[])")).WithArgs(recordingIDsArgument(ids)).WillReturnRows(sqlmock.NewRows([]string{"id", "entry_count"}).AddRow(ids[0], 12))
	rows, err := NewRecordingStore(database, zerolog.Nop()).GetByIDs(context.Background(), ids)
	if err != nil || len(rows) != 1 || rows[0].ID != ids[0] || rows[0].EntryCount != 12 || len(rows[0].Entries) != 0 {
		t.Fatal("metadata-only array lookup failed", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

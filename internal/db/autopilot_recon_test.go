package db

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"

	"ffuuzz/internal/autopilot/contract"
)

func TestReconMetadataSQLSnapshotBoundsAndPrivateProjection(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck // test cleanup
	store := NewRecordingStore(sqlx.NewDb(database, "sqlmock"), zerolog.Nop())
	id := uuid.NewString()
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(reconRecordingsQuery)).WithArgs(sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"id", "kind", "scheme", "host", "port", "entry_count", "oversized"}).AddRow(id, "scenario", "http", "fixture.test", 80, 513, false))
	rows := sqlmock.NewRows([]string{"id", "recording_id", "sequence", "method", "path", "status", "oversized"})
	for i := range 513 {
		rows.AddRow(uuid.NewString(), id, i, "GET", "/private/route", 200, false)
	}
	mock.ExpectQuery(regexp.QuoteMeta(reconExchangesQuery)).WithArgs(sqlmock.AnyArg(), 513).WillReturnRows(rows)
	mock.ExpectCommit()
	result, err := store.ReadReconMetadata(context.Background(), []string{id})
	if err != nil || !result.Truncated || len(result.Exchanges) != 512 || len(result.Recordings) != 1 || result.Recordings[0].EntryCount != 513 || result.Exchanges[511].Sequence != 511 {
		t.Fatal("inventory bounds or source identity lost", len(result.Exchanges), result.Recordings, err)
	}
	for _, private := range []string{"req_headers", "resp_headers", "body_b64", "schema_hints", "request_id", "req_query"} {
		if strings.Contains(reconExchangesQuery, private) || strings.Contains(reconRecordingsQuery, private) {
			t.Fatal("private column loaded by metadata projection", private)
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestReconMetadataRejectsMissingAndInvalidSelection(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck // test cleanup
	store := NewRecordingStore(sqlx.NewDb(database, "sqlmock"), zerolog.Nop())
	id := uuid.NewString()
	for _, ids := range [][]string{nil, {"not-uuid"}, {id, id}} {
		if _, err := store.ReadReconMetadata(context.Background(), ids); !errors.Is(err, contract.ErrInvalid) {
			t.Fatal(err)
		}
	}
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(reconRecordingsQuery)).WithArgs(sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"id", "kind", "scheme", "host", "port", "entry_count", "oversized"}))
	mock.ExpectRollback()
	if _, err := store.ReadReconMetadata(context.Background(), []string{id}); !errors.Is(err, contract.ErrNotFound) {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

package db

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
)

func TestExecutionInputSQLCapturesExactIdentityOrderAndPrivateBytes(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.Close() }()
	store := NewRecordingStore(sqlx.NewDb(database, "sqlmock"), zerolog.Nop())
	id, first, second := uuid.NewString(), uuid.NewString(), uuid.NewString()
	now := time.Now().UTC()
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(executionInputSizeQuery)).WithArgs(sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"bytes", "count"}).AddRow(2048, 2))
	mock.ExpectQuery(regexp.QuoteMeta(executionInputRecordingsQuery)).WithArgs(sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"id", "schema_version", "created_at", "target_scheme", "target_host", "target_port", "target_path", "entry_count", "kind", "source"}).AddRow(id, 1, now, "http", "fixture.test", 80, "/private", 2, "scenario", "json"))
	rows := sqlmock.NewRows([]string{"id", "recording_id", "request_id", "started_at", "duration_ms", "req_method", "req_path", "req_query", "req_headers", "req_schema_hints", "req_body_b64", "req_body_truncated", "resp_status", "resp_headers", "resp_body_b64", "resp_body_truncated", "seq_order", "req_force_query"})
	rows.AddRow(first, id, "ARBITRARY_REQUEST_ID", now, 17, "POST", "/private/setup", "secret=PRIVATE_QUERY", []byte(`{"Authorization":["PRIVATE_AUTH"]}`), []byte(`[]`), "AP8=", false, 200, []byte(`{"Set-Cookie":["PRIVATE_COOKIE"]}`), "", false, 2, true)
	rows.AddRow(second, id, "ARBITRARY_REQUEST_ID", now, 23, "GET", "/private/target", "", []byte(`{}`), nil, "", false, 204, nil, "", false, 9, false)
	mock.ExpectQuery(regexp.QuoteMeta(executionInputExchangesQuery)).WithArgs(sqlmock.AnyArg(), 513).WillReturnRows(rows)
	mock.ExpectCommit()
	metadata, recordings, err := store.ReadReconExecution(context.Background(), []string{id})
	if err != nil || len(recordings) != 1 || len(metadata.Exchanges) != 2 {
		t.Fatal(recordings, metadata, err)
	}
	if recordings[0].ExchangeIDs[0] != first || recordings[0].ExchangeIDs[1] != second || recordings[0].ExchangeSequences[0] != 2 || recordings[0].ExchangeSequences[1] != 9 {
		t.Fatal("database identity/order lost", recordings)
	}
	var session model.RecordingSession
	if json.Unmarshal(recordings[0].Session, &session) != nil || session.Entries[0].Request.BodyB64 != "AP8=" || !session.Entries[0].Request.ForceQuery || session.Entries[0].Request.Headers["Authorization"][0] != "PRIVATE_AUTH" || session.Entries[0].RequestID != "ARBITRARY_REQUEST_ID" {
		t.Fatal("original execution bytes changed")
	}
	bundle, _ := json.Marshal(contract.ExecutionInput{SchemaVersion: 1, TaskID: uuid.NewString(), InventoryID: uuid.NewString(), ConstraintsRef: uuid.NewString(), Recordings: recordings})
	if _, err := contract.ParseExecutionInput(bundle); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestExecutionInputSQLBoundsBeforeLoadingPayloads(t *testing.T) {
	for _, test := range []struct {
		name         string
		bytes, count int64
	}{{"bytes", contract.MaxSnapshotBytes + 1, 1}, {"rows", 100, 513}} {
		t.Run(test.name, func(t *testing.T) {
			database, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = database.Close() }()
			store := NewRecordingStore(sqlx.NewDb(database, "sqlmock"), zerolog.Nop())
			mock.ExpectBegin()
			mock.ExpectQuery(regexp.QuoteMeta(executionInputSizeQuery)).WithArgs(sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"bytes", "count"}).AddRow(test.bytes, test.count))
			mock.ExpectRollback()
			if _, _, err := store.ReadReconExecution(context.Background(), []string{uuid.NewString()}); !errors.Is(err, contract.ErrLimit) {
				t.Fatal(err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestExecutionInputStrictMetadataAndBodyDecode(t *testing.T) {
	for _, row := range []exchangeRow{{ReqHeaders: []byte(`{"X":"invalid header shape"}`)}, {RespHeaders: []byte(`[]`)}, {ReqSchemaHints: []byte(`{}`)}, {ReqBodyB64: "invalid base64"}, {RespBodyB64: "AA*="}} {
		if _, err := strictExecutionExchange(row); !errors.Is(err, contract.ErrInvalid) {
			t.Fatal("accepted incomplete execution data", row, err)
		}
	}
	if !strings.Contains(executionInputSizeQuery, "ffuuzz_payload_size") {
		t.Fatal("SQL payload preflight removed")
	}
}

func TestExecutionInputUnclassifiedSourceDoesNotLoadPrivatePayloads(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.Close() }()
	store := NewRecordingStore(sqlx.NewDb(database, "sqlmock"), zerolog.Nop())
	id := uuid.NewString()
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta(executionInputSizeQuery)).WithArgs(sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"bytes", "count"}).AddRow(1024, 1))
	mock.ExpectQuery(regexp.QuoteMeta(executionInputRecordingsQuery)).WithArgs(sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"id", "schema_version", "created_at", "target_scheme", "target_host", "target_port", "target_path", "entry_count", "kind", "source"}).AddRow(id, 1, time.Now(), "http", "fixture.test", 80, "/private", 1, "unclassified", "json"))
	mock.ExpectRollback()
	if _, _, err := store.ReadReconExecution(context.Background(), []string{id}); !errors.Is(err, contract.ErrExecutionInputsUnavailable) {
		t.Fatal("read-only source silently became executable", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

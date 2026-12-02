package db

import (
	"context"
	"database/sql/driver"
	"errors"
	"reflect"
	"regexp"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
)

func streamColumns() []string {
	return []string{"source_order", "seed.id", "seed.schema_version", "seed.created_at", "seed.target_scheme", "seed.target_host", "seed.target_port", "seed.target_path", "seed.entry_count", "has_exchange", "id", "recording_id", "request_id", "started_at", "duration_ms", "req_method", "req_path", "req_query", "req_headers", "req_schema_hints", "req_body_b64", "req_body_truncated", "resp_status", "resp_headers", "resp_body_b64", "resp_body_truncated", "seq_order"}
}
func streamValues(order int, id, req string, present bool) []driver.Value {
	return []driver.Value{order, id, 1, time.Unix(100, 0), "http", "example.invalid", 80, "/items", 2, present, req, id, req, nil, 2, "POST", "/items", "a=b", []byte(`{"X-Multi":["a","b"]}`), []byte(`[{"name":"a","location":"query","type":"string"}]`), "AAECAw==", false, 201, []byte(`{}`), "e30=", false, 0}
}

func TestStreamCorpusOrderEmptyDuplicatePayloadAndCommit(t *testing.T) {
	d, mock := newTestDB(t)
	s := NewRecordingStore(d, zerolog.Nop())
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT COALESCE\\(SUM").WillReturnRows(sqlmock.NewRows([]string{"bytes", "count"}).AddRow(1000, 5))
	rows := sqlmock.NewRows(streamColumns()).AddRow(streamValues(1, "a", "first", true)...).AddRow(streamValues(1, "a", "second", true)...).AddRow(streamValues(2, "empty", "", false)...).AddRow(streamValues(4, "a", "first", true)...).AddRow(streamValues(4, "a", "second", true)...)
	mock.ExpectQuery(regexp.QuoteMeta(corpusStreamQuery)).WillReturnRows(rows).RowsWillBeClosed()
	mock.ExpectCommit()
	var got []model.RecordingSession
	if err := s.VisitCorpusWithin(context.Background(), []string{"a", "empty", "missing", "a"}, model.DefaultStorageLimits(), func(session model.RecordingSession) error { got = append(got, session); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[1].ID != "empty" || len(got[1].Entries) != 0 || !reflect.DeepEqual(got[0], got[2]) {
		t.Fatal("stream changed recording order/duplicates")
	}
	e := got[0].Entries[1]
	if e.RequestID != "second" || e.Request.BodyB64 != "AAECAw==" || len(e.Request.Headers["X-Multi"]) != 2 || len(e.Request.SchemaHints) != 1 {
		t.Fatal("payload changed", e)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestStreamCorpusRejectsBeforeLoadingAndRollsBack(t *testing.T) {
	for _, mode := range []string{"quota", "consumer", "rows"} {
		t.Run(mode, func(t *testing.T) {
			d, mock := newTestDB(t)
			s := NewRecordingStore(d, zerolog.Nop())
			limits := model.DefaultStorageLimits()
			bytes := int64(1)
			if mode == "quota" {
				bytes = limits.CorpusBytes + 1
			}
			mock.ExpectBegin()
			mock.ExpectQuery("SELECT COALESCE\\(SUM").WillReturnRows(sqlmock.NewRows([]string{"bytes", "count"}).AddRow(bytes, 1))
			want := errors.New("failure")
			if mode != "quota" {
				rows := sqlmock.NewRows(streamColumns()).AddRow(streamValues(1, "a", "one", true)...)
				if mode == "rows" {
					rows.RowError(0, want)
				}
				mock.ExpectQuery(regexp.QuoteMeta(corpusStreamQuery)).WillReturnRows(rows).RowsWillBeClosed()
			} else {
				want = model.ErrStorageLimit
			}
			mock.ExpectRollback()
			err := s.VisitCorpusWithin(context.Background(), []string{"a"}, limits, func(model.RecordingSession) error { return want })
			if !errors.Is(err, want) {
				t.Fatal(err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestStreamCorpusBatchesInOneTransaction(t *testing.T) {
	d, mock := newTestDB(t)
	s := NewRecordingStore(d, zerolog.Nop())
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT COALESCE\\(SUM").WillReturnRows(sqlmock.NewRows([]string{"bytes", "count"}).AddRow(0, 0))
	for range 2 {
		mock.ExpectQuery(regexp.QuoteMeta(corpusStreamQuery)).WillReturnRows(sqlmock.NewRows(streamColumns())).RowsWillBeClosed()
	}
	mock.ExpectCommit()
	if err := s.VisitCorpusWithin(context.Background(), make([]string, 257), model.DefaultStorageLimits(), func(model.RecordingSession) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

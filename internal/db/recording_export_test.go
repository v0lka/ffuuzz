package db

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
)

var exportColumns = []string{
	"id", "schema_version", "created_at", "target_scheme", "target_host", "target_port", "target_path", "entry_count",
	"kind", "source",
	"exchange_id", "request_id", "started_at", "duration_ms", "req_method", "req_path", "req_query", "req_headers", "req_schema_hints", "req_body_b64", "req_body_truncated",
	"resp_status", "resp_headers", "resp_body_b64", "resp_body_truncated",
	"req_force_query",
}

func exportTestRow(id string, ex *model.Exchange) []driver.Value {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	row := []driver.Value{id, 1, now, "https", "example.com", 443, "/a", 2, "scenario", "json"}
	if ex == nil {
		return append(row, nil, "", now, int64(0), "", "", "", nil, nil, "", false, 0, nil, "", false, false)
	}
	headers, _ := json.Marshal(ex.Request.Headers)
	hints, _ := json.Marshal(ex.Request.SchemaHints)
	responseHeaders, _ := json.Marshal(ex.Response.Headers)
	return append(row, "exchange", ex.RequestID, ex.StartedAt, ex.DurationMs, ex.Request.Method, ex.Request.Path, ex.Request.Query, headers, hints, ex.Request.BodyB64, ex.Request.BodyTruncated,
		ex.Response.Status, responseHeaders, ex.Response.BodyB64, ex.Response.BodyTruncated, ex.Request.ForceQuery)
}
func exportTestExchange() model.Exchange {
	return model.Exchange{
		RequestID: "request", StartedAt: time.Date(2026, 1, 2, 3, 4, 6, 0, time.UTC), DurationMs: 31,
		Request: model.RequestData{Method: "POST", Path: "/a", Query: "q=1", Headers: map[string][]string{"X-Request": {"one", "two"}}, BodyB64: "YWJj", BodyTruncated: true,
			SchemaHints: []model.ParameterHint{{Name: "name", Location: "body", Type: "string", OriginalValue: "test"}}},
		Response: model.ResponseData{Status: 201, Headers: map[string][]string{"X-Response": {"yes"}}, BodyB64: "0J/RgNC40LLQtdGC", BodyTruncated: true},
	}
}
func TestRecordingExportWalkPreservesRowsAndClosesCursor(t *testing.T) {
	database, mock := newTestDB(t)
	store := NewRecordingStore(database, zerolog.Nop())
	ex := exportTestExchange()
	rows := sqlmock.NewRows(exportColumns).AddRow(exportTestRow("one", &ex)...).AddRow(exportTestRow("one", &ex)...).AddRow(exportTestRow("empty", nil)...)
	mock.ExpectQuery(regexp.QuoteMeta(recordingExportQuery)).WithArgs("example.com", `/a\_\%%`, "", 0).WillReturnRows(rows).RowsWillBeClosed()
	var ids []string
	err := store.WalkExport(context.Background(), model.RecordingFilter{Host: "example.com", PathPrefix: `/a_%`}, func(s model.RecordingSession, value *model.Exchange) error {
		ids = append(ids, s.ID)
		if s.Entries != nil || s.Target.Host != "example.com" || s.EntryCount != 2 {
			t.Fatal(s)
		}
		if s.ID == "empty" {
			if value != nil {
				t.Fatal("empty recording gained exchange")
			}
		} else if value == nil || !reflect.DeepEqual(*value, ex) {
			t.Fatalf("exchange differs: %+v", value)
		}
		return nil
	})
	if err != nil || !reflect.DeepEqual(ids, []string{"one", "one", "empty"}) {
		t.Fatal(err, ids)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
func TestRecordingExportStopsAndClosesOnFailure(t *testing.T) {
	sentinel := errors.New("callback failed")
	for _, failure := range []string{"callback", "cancel", "scan", "rows", "query"} {
		t.Run(failure, func(t *testing.T) {
			database, mock := newTestDB(t)
			store := NewRecordingStore(database, zerolog.Nop())
			ex := exportTestExchange()
			row := exportTestRow("one", &ex)
			if failure == "scan" {
				row[1] = "not an integer"
			}
			rows := sqlmock.NewRows(exportColumns).AddRow(row...).AddRow(exportTestRow("two", &ex)...)
			if failure == "rows" {
				rows.RowError(1, sentinel)
			}
			expectation := mock.ExpectQuery(regexp.QuoteMeta(recordingExportQuery)).WithArgs("", "", "", 0)
			if failure == "query" {
				expectation.WillReturnError(sentinel)
			} else {
				expectation.WillReturnRows(rows).RowsWillBeClosed()
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			visits := 0
			err := store.WalkExport(ctx, model.RecordingFilter{}, func(model.RecordingSession, *model.Exchange) error {
				visits++
				if failure == "callback" {
					return sentinel
				}
				if failure == "cancel" {
					cancel()
				}
				return nil
			})
			if err == nil {
				t.Fatal("expected failure")
			}
			if failure == "callback" && (!errors.Is(err, sentinel) || visits != 1) {
				t.Fatal(err, visits)
			}
			if failure == "cancel" && (!errors.Is(err, context.Canceled) || visits != 1) {
				t.Fatal(err, visits)
			}
			if failure == "rows" && !errors.Is(err, sentinel) {
				t.Fatal(err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

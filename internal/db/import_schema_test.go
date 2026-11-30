package db

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/openapi"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
)

func TestOpenAPIHintsSurviveRecordingWriteAndRead(t *testing.T) {
	spec := []byte(`{"openapi":"3.0.3","info":{"title":"test","version":"1"},"paths":{"/users":{"post":{"requestBody":{"content":{"application/json":{"schema":{"type":"object","properties":{"age":{"type":"integer","minimum":1,"maximum":10},"email":{"type":"string","format":"email"}}}}}},"responses":{"201":{"description":"ok"}}}}}}`)
	parsed, err := openapi.Parse(spec)
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := openapi.GenerateSeeds(parsed, spec, openapi.Options{})
	if err != nil {
		t.Fatal(err)
	}
	session := sessions[0]
	ex := session.Entries[0]
	database, mock := newTestDB(t)
	store := NewRecordingStore(database, zerolog.Nop())
	requestHeaders, _ := json.Marshal(ex.Request.Headers)
	responseHeaders, _ := json.Marshal(ex.Response.Headers)
	hints, _ := json.Marshal(ex.Request.SchemaHints)
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO recordings").WithArgs(session.ID, session.SchemaVersion, session.CreatedAt, session.Target.Scheme, session.Target.Host, session.Target.Port, session.Target.Path, 1, session.Kind, session.Source).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO exchanges").WithArgs(session.ID, ex.RequestID, ex.StartedAt, ex.DurationMs, ex.Request.Method, ex.Request.Path, ex.Request.Query, requestHeaders, hints, ex.Request.BodyB64, false, ex.Response.Status, responseHeaders, ex.Response.BodyB64, false, 0, false).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	inserted, err := store.Upsert(context.Background(), session)
	if err != nil || !inserted {
		t.Fatal(inserted, err)
	}
	mock.ExpectQuery("SELECT .+ FROM recordings WHERE id").WithArgs(session.ID).WillReturnRows(sqlmock.NewRows(recordingColumns()).AddRow(session.ID, 1, session.CreatedAt, session.Target.Scheme, session.Target.Host, session.Target.Port, session.Target.Path, 1))
	columns := []string{"id", "recording_id", "request_id", "started_at", "duration_ms", "req_method", "req_path", "req_query", "req_headers", "req_schema_hints", "req_body_b64", "req_body_truncated", "resp_status", "resp_headers", "resp_body_b64", "resp_body_truncated", "seq_order"}
	mock.ExpectQuery("SELECT .+ FROM exchanges WHERE recording_id").WithArgs(session.ID).WillReturnRows(sqlmock.NewRows(columns).AddRow("exchange", session.ID, ex.RequestID, ex.StartedAt, ex.DurationMs, ex.Request.Method, ex.Request.Path, ex.Request.Query, requestHeaders, hints, ex.Request.BodyB64, false, ex.Response.Status, responseHeaders, ex.Response.BodyB64, false, 0))
	loaded, err := store.GetByID(context.Background(), session.ID, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if loaded == nil || len(loaded.Entries) != 1 || !reflect.DeepEqual(loaded.Entries[0].Request.SchemaHints, ex.Request.SchemaHints) {
		t.Fatalf("persisted schema hints lost: %+v", loaded)
	}
	var decoded []model.ParameterHint
	_ = json.Unmarshal(hints, &decoded)
	if len(decoded) != 2 || decoded[0].Type != "integer" || decoded[0].Maximum == nil || *decoded[0].Maximum != 10 || decoded[1].Format != "email" {
		t.Fatal("constraints lost")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

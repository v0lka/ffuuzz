package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
)

func browserCaptureFixture() model.BrowserCaptureSession {
	now := time.Now().UTC().Truncate(time.Microsecond)
	return model.BrowserCaptureSession{
		BrowserCaptureConfig:   model.BrowserCaptureConfig{ID: uuid.NewString(), TargetURL: "https://browser.test/", AllowedOrigins: []string{"https://browser.test"}},
		CreatedAt:              now,
		BrowserCaptureProgress: model.BrowserCaptureProgress{Status: "running", UpdatedAt: now, StartedAt: &now},
	}
}

func browserRecordingFixture() model.RecordingSession {
	now := time.Now().UTC().Truncate(time.Microsecond)
	return model.RecordingSession{
		ID: uuid.NewString(), SchemaVersion: 1, Kind: model.RecordingIndependent, Source: "proxy", CreatedAt: now,
		Target: model.TargetInfo{Scheme: "https", Host: "browser.test", Port: 443, Path: "/same"}, EntryCount: 1,
		Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: now,
			Request:  model.RequestData{Method: "POST", Path: "/a%2Fb", Query: "x=a+b&x=a%2Bb", ForceQuery: true, BodyB64: "AP8=", Headers: map[string][]string{"X-Order": {"first", "second"}}},
			Response: model.ResponseData{Status: 201, BodyB64: "//4="}}},
	}
}

func browserSessionRows(t *testing.T, session model.BrowserCaptureSession, saved int) *sqlmock.Rows {
	t.Helper()
	config, err := json.Marshal(session.BrowserCaptureConfig)
	if err != nil {
		t.Fatal(err)
	}
	progress, err := json.Marshal(session.BrowserCaptureProgress)
	if err != nil {
		t.Fatal(err)
	}
	return sqlmock.NewRows([]string{"id", "config", "created_at", "status", "progress", "saved"}).
		AddRow(session.ID, config, session.CreatedAt, session.Status, progress, saved)
}

func expectBrowserAppend(mock sqlmock.Sqlmock, id string, recording model.RecordingSession) {
	mock.ExpectBegin()
	mock.ExpectExec(`SELECT id FROM storage_budget WHERE id FOR UPDATE`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`SELECT session_id FROM browser_capture_recordings WHERE id=\$1`).WithArgs(recording.ID).WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery(`SELECT status FROM browser_capture_sessions WHERE id=\$1 FOR SHARE`).WithArgs(id).
		WillReturnRows(sqlmock.NewRows([]string{"status"}).AddRow("running"))
	mock.ExpectExec(`INSERT INTO recordings`).WithArgs(recording.ID, recording.SchemaVersion, recording.CreatedAt,
		recording.Target.Scheme, recording.Target.Host, recording.Target.Port, recording.Target.Path, 1, model.RecordingIndependent, "proxy").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO exchanges`).WillReturnResult(sqlmock.NewResult(0, 1))
}

func TestBrowserCaptureCreateReconcilesLostAcknowledgement(t *testing.T) {
	db, mock := newTestDB(t)
	store, session := NewBrowserCaptureStore(db), browserCaptureFixture()
	ack := errors.New("lost creation acknowledgement")
	mock.ExpectExec(`INSERT INTO browser_capture_sessions`).WillReturnError(ack)
	if _, _, err := store.Create(context.Background(), session); !errors.Is(err, ack) {
		t.Fatal("uncertain create reported success", err)
	}
	// The retry observes the original immutable row rather than resetting it.
	mock.ExpectExec(`INSERT INTO browser_capture_sessions`).WillReturnResult(sqlmock.NewResult(0, 0))
	saved := session
	saved.Stats.Attempted, saved.Stats.Failed = 3, 1
	mock.ExpectQuery(`SELECT s.id,s.config,s.created_at,s.status,s.progress`).WithArgs(session.ID).WillReturnRows(browserSessionRows(t, saved, 2))
	got, created, err := store.Create(context.Background(), session)
	if err != nil || created || got == nil || got.ID != session.ID || !got.CreatedAt.Equal(session.CreatedAt) || got.Stats.Saved != 2 || got.Stats.Attempted != 3 {
		t.Fatal("retry lost the committed session/provenance", got, created, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestBrowserCaptureAppendReconcilesCommitAcknowledgementWithoutAppending(t *testing.T) {
	db, mock := newTestDB(t)
	store, session, recording := NewBrowserCaptureStore(db), browserCaptureFixture(), browserRecordingFixture()
	ack := errors.New("lost capture commit acknowledgement")
	expectBrowserAppend(mock, session.ID, recording)
	mock.ExpectExec(`INSERT INTO browser_capture_recordings`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit().WillReturnError(ack)
	if err := store.Append(context.Background(), session.ID, recording); !errors.Is(err, ack) {
		t.Fatal("uncertain capture reported success", err)
	}
	mock.ExpectBegin()
	mock.ExpectExec(`SELECT id FROM storage_budget WHERE id FOR UPDATE`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`SELECT session_id FROM browser_capture_recordings WHERE id=\$1`).WithArgs(recording.ID).
		WillReturnRows(sqlmock.NewRows([]string{"session_id"}).AddRow(session.ID))
	mock.ExpectCommit()
	if err := store.Append(context.Background(), session.ID, recording); err != nil {
		t.Fatal("durable membership did not settle retry", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestBrowserCaptureAppendRollsBackFailedMembership(t *testing.T) {
	db, mock := newTestDB(t)
	store, session, recording := NewBrowserCaptureStore(db), browserCaptureFixture(), browserRecordingFixture()
	failure := errors.New("membership rejected")
	expectBrowserAppend(mock, session.ID, recording)
	mock.ExpectExec(`INSERT INTO browser_capture_recordings`).WillReturnError(failure)
	mock.ExpectRollback()
	if err := store.Append(context.Background(), session.ID, recording); !errors.Is(err, failure) {
		t.Fatal("provenance failure was acknowledged", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestBrowserCaptureAppendRejectsForeignMembership(t *testing.T) {
	db, mock := newTestDB(t)
	store, recording := NewBrowserCaptureStore(db), browserRecordingFixture()
	mock.ExpectBegin()
	mock.ExpectExec(`SELECT id FROM storage_budget WHERE id FOR UPDATE`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`SELECT session_id FROM browser_capture_recordings WHERE id=\$1`).WithArgs(recording.ID).
		WillReturnRows(sqlmock.NewRows([]string{"session_id"}).AddRow(uuid.NewString()))
	mock.ExpectRollback()
	if err := store.Append(context.Background(), uuid.NewString(), recording); err == nil {
		t.Fatal("foreign membership was accepted")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestBrowserCaptureAdmissionRejectsWrongRecordingSemantics(t *testing.T) {
	db, mock := newTestDB(t)
	store := NewBrowserCaptureStore(db)
	for _, change := range []func(*model.RecordingSession){
		func(s *model.RecordingSession) { s.Kind = model.RecordingScenario },
		func(s *model.RecordingSession) { s.Source = "crawl" },
		func(s *model.RecordingSession) { s.Entries = nil },
		func(s *model.RecordingSession) { s.Entries = append(s.Entries, s.Entries[0]) },
	} {
		recording := browserRecordingFixture()
		change(&recording)
		if err := store.Append(context.Background(), uuid.NewString(), recording); err == nil {
			t.Fatal("non-independent browser capture reached SQL")
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestBrowserCaptureSettlementUsesReservedControlPool(t *testing.T) {
	data, dataMock := newTestDB(t)
	control, controlMock := newTestDB(t)
	store := (&Database{DB: data, control: control}).NewBrowserCaptureStore()
	session := browserCaptureFixture()
	controlMock.ExpectQuery(`FROM browser_capture_sessions s WHERE s.id=\$1`).WithArgs(session.ID).
		WillReturnRows(browserSessionRows(t, session, 2))
	if read, err := store.GetForSettlement(context.Background(), session.ID); err != nil || read == nil || read.Stats.Saved != 2 {
		t.Fatalf("reserved readback: %+v, %v", read, err)
	}
	progress := session.BrowserCaptureProgress
	progress.Status = "completed"
	controlMock.ExpectExec(`UPDATE browser_capture_sessions SET status=\$2,progress=\$3`).WillReturnResult(sqlmock.NewResult(0, 1))
	if err := store.Update(context.Background(), uuid.NewString(), progress); err != nil {
		t.Fatal(err)
	}
	controlMock.ExpectExec(`UPDATE browser_capture_sessions SET status='interrupted'`).WillReturnResult(sqlmock.NewResult(0, 1))
	if err := store.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	progress.Reason = strings.Repeat("x", 4097)
	if err := store.Update(context.Background(), uuid.NewString(), progress); err == nil {
		t.Fatal("unbounded progress reached SQL")
	}
	if err := controlMock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	if err := dataMock.ExpectationsWereMet(); err != nil {
		t.Fatal("settlement borrowed the evidence pool", err)
	}
}

func TestBrowserCapturePaginationAndMissingSession(t *testing.T) {
	db, mock := newTestDB(t)
	store := NewBrowserCaptureStore(db)
	for _, p := range [][2]int{{0, 0}, {51, 0}, {1, -1}, {1, 1000001}} {
		if _, err := store.List(context.Background(), p[0], p[1]); err == nil {
			t.Fatal("unbounded session page accepted", p)
		}
		if _, err := store.Recordings(context.Background(), uuid.NewString(), p[0], p[1]); err == nil {
			t.Fatal("unbounded provenance page accepted", p)
		}
	}
	session := browserCaptureFixture()
	mock.ExpectQuery(`SELECT s.id,s.config,s.created_at,s.status,s.progress`).WithArgs(session.ID).WillReturnError(sql.ErrNoRows)
	if got, err := store.Get(context.Background(), session.ID); err != nil || got != nil {
		t.Fatal("missing session was fabricated", got, err)
	}
	mock.ExpectQuery(`ORDER BY s.created_at DESC,s.id DESC LIMIT \$1 OFFSET \$2`).WithArgs(2, 0).
		WillReturnRows(browserSessionRows(t, session, 0).AddRow(session.ID, []byte(`{}`), session.CreatedAt, session.Status, []byte(`{}`), 0))
	page, err := store.List(context.Background(), 1, 0)
	if err != nil || !page.HasMore || len(page.Items) != 1 || page.Items[0].ID != session.ID {
		t.Fatal("lookahead was decoded as a page member", page, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

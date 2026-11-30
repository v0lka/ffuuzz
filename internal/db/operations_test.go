package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

func TestOperationStoreDuplicateKeepsResultAndRejectsChangedArguments(t *testing.T) {
	database, mock := newTestDB(t)
	s := NewOperationStore(database)
	now := time.Now().UTC()
	old := operations.Operation{ID: "old", Kind: "import_recordings", KeyHash: "keyhash", Fingerprint: "fingerprint", Status: "COMPLETED", CreatedAt: now, UpdatedAt: now, Result: json.RawMessage(`{"imported":1}`)}
	rows := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{"id", "kind", "key_hash", "fingerprint", "status", "resource_id", "error_code", "created_at", "updated_at", "result"}).AddRow(old.ID, old.Kind, old.KeyHash, old.Fingerprint, old.Status, "", "", now, now, []byte(old.Result))
	}
	for _, changed := range []bool{false, true} {
		in := old
		in.ID = "new"
		if changed {
			in.Fingerprint = "different"
		}
		mock.ExpectExec("INSERT INTO operation_requests").WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery("SELECT .+ FROM operation_requests WHERE key_hash").WithArgs(old.KeyHash).WillReturnRows(rows())
		got, created, err := s.Claim(context.Background(), in)
		if changed {
			if operations.PublicError(err).Code != "IDEMPOTENCY_CONFLICT" {
				t.Fatal(err)
			}
			continue
		}
		if err != nil || created || got.ID != "old" || string(got.Result) != string(old.Result) {
			t.Fatal(got, created, err)
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestAtomicReproduceEnqueueDoesNotOverwriteActiveWork(t *testing.T) {
	for _, status := range []string{string(model.ReproduceEnqueued), string(model.ReproduceRunning)} {
		t.Run(status, func(t *testing.T) {
			database, mock := newTestDB(t)
			s := NewFindingStore(database, zerolog.Nop())
			expectManualReproductionAdmission(mock, status)
			mock.ExpectRollback()
			accepted, err := s.EnqueueReproduce(context.Background(), "finding", 3)
			if !errors.Is(err, model.ErrReproductionConflict) || accepted != nil {
				t.Fatal(accepted, err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func expectManualReproductionAdmission(mock sqlmock.Sqlmock, status string) {
	mock.ExpectBegin()
	mock.ExpectExec("SELECT id FROM storage_budget WHERE id FOR UPDATE").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(regexp.QuoteMeta(`SELECT COALESCE(reproduce_status,'') FROM findings WHERE id=$1 FOR UPDATE`)).
		WithArgs("finding").WillReturnRows(sqlmock.NewRows([]string{"reproduce_status"}).AddRow(status))
}

const manualReproductionTaskFence = `SELECT EXISTS(SELECT 1 FROM autopilot_reproduction_attempts
 WHERE finding_id=$1 AND state IN ('reserved','running','unknown'))`

func TestManualReproductionEnqueueRejectsTaskOwnedWork(t *testing.T) {
	database, mock := newTestDB(t)
	s := NewFindingStore(database, zerolog.Nop())
	expectManualReproductionAdmission(mock, string(model.ReproduceFailed))
	mock.ExpectQuery(regexp.QuoteMeta(manualReproductionTaskFence)).WithArgs("finding").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	mock.ExpectRollback()
	accepted, err := s.EnqueueReproduce(context.Background(), "finding", 3)
	if accepted != nil || !errors.Is(err, model.ErrReproductionConflict) {
		t.Fatal(accepted, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestManualReproductionEnqueuePreservesLegacyGeneration(t *testing.T) {
	for _, status := range []string{"", string(model.ReproducePending), string(model.ReproduceFailed), string(model.ReproduceConfirmed), string(model.ReproduceNotReproduced), string(model.ReproduceInconclusive)} {
		t.Run(status, func(t *testing.T) {
			database, mock := newTestDB(t)
			s := NewFindingStore(database, zerolog.Nop())
			expectManualReproductionAdmission(mock, status)
			mock.ExpectQuery(regexp.QuoteMeta(manualReproductionTaskFence)).WithArgs("finding").
				WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
			mock.ExpectQuery("UPDATE findings SET reproduce_status.+NOT IN").
				WithArgs("finding", 3, sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"reproduce_attempt_id"}).AddRow(uuid.NewString()))
			mock.ExpectCommit()
			accepted, err := s.EnqueueReproduce(context.Background(), "finding", 3)
			if err != nil || accepted == nil || accepted.FindingID != "finding" || accepted.Runs != 3 || accepted.Status != model.ReproduceEnqueued {
				t.Fatal(accepted, err)
			}
			if _, err := uuid.Parse(accepted.ID); err != nil {
				t.Fatal("invalid manual attempt identity", err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestManualReproductionEnqueueDoesNotIgnoreFenceReadFailure(t *testing.T) {
	database, mock := newTestDB(t)
	s := NewFindingStore(database, zerolog.Nop())
	expectManualReproductionAdmission(mock, "")
	want := errors.New("ledger unavailable")
	mock.ExpectQuery(regexp.QuoteMeta(manualReproductionTaskFence)).WithArgs("finding").WillReturnError(want)
	mock.ExpectRollback()
	accepted, err := s.EnqueueReproduce(context.Background(), "finding", 3)
	if accepted != nil || !errors.Is(err, want) {
		t.Fatal(accepted, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestManualReproductionEnqueueMissingFindingKeepsConflict(t *testing.T) {
	database, mock := newTestDB(t)
	s := NewFindingStore(database, zerolog.Nop())
	mock.ExpectBegin()
	mock.ExpectExec("SELECT id FROM storage_budget WHERE id FOR UPDATE").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("SELECT COALESCE.+FROM findings.+FOR UPDATE").WithArgs("finding").WillReturnError(sql.ErrNoRows)
	mock.ExpectRollback()
	accepted, err := s.EnqueueReproduce(context.Background(), "finding", 3)
	if accepted != nil || !errors.Is(err, model.ErrReproductionConflict) {
		t.Fatal(accepted, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestManualReproductionEnqueueDoesNotAcknowledgeFailedCommit(t *testing.T) {
	database, mock := newTestDB(t)
	s := NewFindingStore(database, zerolog.Nop())
	expectManualReproductionAdmission(mock, "")
	mock.ExpectQuery(regexp.QuoteMeta(manualReproductionTaskFence)).WithArgs("finding").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	mock.ExpectQuery("UPDATE findings SET reproduce_status.+NOT IN").
		WithArgs("finding", 3, sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"reproduce_attempt_id"}).AddRow(uuid.NewString()))
	want := errors.New("commit acknowledgement unavailable")
	mock.ExpectCommit().WillReturnError(want)
	accepted, err := s.EnqueueReproduce(context.Background(), "finding", 3)
	if accepted != nil || !errors.Is(err, want) {
		t.Fatal(accepted, err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// Fixtures use production admission and claim rather than an unguarded status setter.
func claimFixtureReproduction(ctx context.Context, s *FindingStore, id string) error {
	if _, err := s.EnqueueReproduce(ctx, id, 3); err != nil {
		return err
	}
	_, err := s.ClaimReproduction(ctx)
	return err
}

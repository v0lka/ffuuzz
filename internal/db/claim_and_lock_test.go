package db

import (
	"context"
	"errors"
	"testing"

	"ffuuzz/internal/operations"
	"github.com/DATA-DOG/go-sqlmock"
)

func TestRunningLastBatchItemCannotAppearIdle(t *testing.T) {
	db, mock := newTestDB(t)
	mock.ExpectBegin()
	mock.ExpectExec("SELECT id FROM storage_budget").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("SELECT .* FROM analysis_jobs WHERE id").WithArgs("job").WillReturnRows(sqlmock.NewRows([]string{"id", "status", "running", "queued"}).AddRow("job", "running", 1, 0))
	mock.ExpectRollback()
	item, err := NewAnalysisJobStore(db).ClaimBatchItem(context.Background(), "job")
	if item != nil || operations.PublicError(err).Code != "ANALYSIS_BUSY" {
		t.Fatal("running last item appeared idle", item, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestLayoutLockSQLFailureIsNotReportedAsRuntimeOwnership(t *testing.T) {
	db, mock := newTestDB(t)
	cause := errors.New("connection unavailable")
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT pg_try_advisory_xact_lock").WillReturnError(cause)
	mock.ExpectRollback()
	if err := (&Database{DB: db}).SetFindingsPartitioning(context.Background(), true); !errors.Is(err, cause) {
		t.Fatal("layout lock lost SQL cause", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

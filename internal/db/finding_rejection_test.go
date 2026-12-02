package db

import (
	"context"
	"errors"
	"testing"

	"ffuuzz/internal/model"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

// Only a pre-commit failure proves that this publication did not happen.
func TestFindingInsertRejectionAndUnknownCommit(t *testing.T) {
	for _, commit := range []bool{false, true} {
		t.Run(map[bool]string{false: "quota_rejected", true: "commit_unknown"}[commit], func(t *testing.T) {
			db, mock := newTestDB(t)
			mock.ExpectBegin()
			mock.ExpectExec("SELECT pg_advisory_xact_lock").WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectQuery("SELECT EXISTS").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
			if commit {
				mock.ExpectExec("INSERT INTO findings").WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectCommit().WillReturnError(errors.New("connection lost"))
			} else {
				mock.ExpectExec("INSERT INTO findings").WillReturnError(&pq.Error{Code: "53100", Message: "FFUUZZ_STORAGE_LIMIT"})
				mock.ExpectRollback()
			}
			err := NewFindingStore(db, zerolog.Nop()).Create(context.Background(), model.Finding{CampaignID: "campaign", Signature: "signature"})
			if err == nil || errors.Is(err, model.ErrFindingRejected) == commit || errors.Is(err, model.ErrStorageLimit) == commit {
				t.Fatal(err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Batch failures have the same rejection and quota contract as single inserts.
func TestFindingBatchQuotaRejection(t *testing.T) {
	db, mock := newTestDB(t)
	mock.ExpectBegin()
	mock.ExpectExec("SELECT pg_advisory_xact_lock").WillReturnError(&pq.Error{Code: "53100", Message: "FFUUZZ_STORAGE_LIMIT"})
	mock.ExpectRollback()
	errs := NewFindingStore(db, zerolog.Nop()).CreateBatchWithArtifacts(context.Background(), []model.Finding{{CampaignID: "campaign", Signature: "signature"}}, []model.Artifact{{ID: "artifact"}})
	if len(errs) != 1 || !errors.Is(errs[0], model.ErrFindingRejected) || !errors.Is(errs[0], model.ErrStorageLimit) {
		t.Fatal(errs)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// A failed COMMIT acknowledgement cannot be treated as a rejected batch.
func TestFindingBatchUnknownCommitRetainsUncertainty(t *testing.T) {
	db, mock := newTestDB(t)
	mock.ExpectBegin()
	mock.ExpectExec("SELECT pg_advisory_xact_lock").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("SELECT f.campaign_id").WillReturnRows(sqlmock.NewRows([]string{"campaign_id", "signature"}))
	mock.ExpectExec("INSERT INTO findings").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO artifacts").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE campaigns SET findings_total").WithArgs(1, sqlmock.AnyArg(), "campaign").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit().WillReturnError(errors.New("connection lost"))
	errs := NewFindingStore(db, zerolog.Nop()).CreateBatchWithArtifacts(context.Background(), []model.Finding{{CampaignID: "campaign", Signature: "signature"}}, []model.Artifact{{ID: "artifact"}})
	if len(errs) != 1 || errs[0] == nil || errors.Is(errs[0], model.ErrFindingRejected) {
		t.Fatal(errs)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

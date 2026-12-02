package db

import (
	"context"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/DATA-DOG/go-sqlmock"
	"testing"
)

func TestBatchAnalysisGateRollsBackBeforeReservingOrCalling(t *testing.T) {
	d, m := newTestDB(t)
	history := NewLearningStore(d)
	m.ExpectBegin()
	m.ExpectExec("SELECT id FROM storage_budget").WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectQuery("SELECT NOT cancel_requested").WithArgs("job", "campaign").WillReturnRows(sqlmock.NewRows([]string{"allowed"}).AddRow(true))
	m.ExpectExec("UPDATE analysis_job_items SET analysis_id").WithArgs("job", 0, "finding", "analysis").WillReturnResult(sqlmock.NewResult(0, 0))
	m.ExpectRollback()
	err := history.BeginAnalysis(context.Background(), "campaign", model.AnalysisRun{ID: "analysis", FindingID: "finding", BatchJobID: "job"})
	if operations.PublicError(err).Code != "ANALYSIS_BUSY" {
		t.Fatal(err)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

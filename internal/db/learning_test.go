package db

import (
	"context"
	"encoding/json"
	"errors"
	"ffuuzz/internal/model"
	"github.com/DATA-DOG/go-sqlmock"
	"testing"
	"time"
)

func TestReviewCASLocksQuotaBeforeFindingAndRejectsStaleRevision(t *testing.T) {
	d, m := newTestDB(t)
	s := NewLearningStore(d)
	m.ExpectBegin()
	m.ExpectExec("SELECT id FROM storage_budget WHERE id FOR UPDATE").WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectQuery("SELECT id FROM findings").WithArgs("finding", "campaign").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("finding"))
	m.ExpectQuery("SELECT COALESCE").WithArgs("finding").WillReturnRows(sqlmock.NewRows([]string{"revision"}).AddRow(2))
	m.ExpectRollback()
	err := s.AddReview(context.Background(), "campaign", model.FindingReview{FindingID: "finding", Revision: 2}, 1)
	if !errors.Is(err, model.ErrReviewConflict) {
		t.Fatal(err)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestAnalysisHistoryPageExcludesInputAndReservation(t *testing.T) {
	d, m := newTestDB(t)
	s := NewLearningStore(d)
	r := model.AnalysisRun{ID: "attempt", FindingID: "finding", Status: "failed", StartedAt: time.Now(), ErrorCode: "CANCELED"}
	b, _ := json.Marshal(r)
	m.ExpectQuery("SELECT data-'input'-'_reserve' AS data FROM finding_analysis_runs").WithArgs("finding", 50, 0).WillReturnRows(sqlmock.NewRows([]string{"data"}).AddRow(b))
	rows, err := s.ListAnalyses(context.Background(), "finding", 50, 0)
	if err != nil || len(rows) != 1 || len(rows[0].Input) != 0 || rows[0].ErrorCode != "CANCELED" {
		t.Fatal(rows, err)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

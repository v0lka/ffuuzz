package db

import (
	"context"
	"database/sql"
	"regexp"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/DATA-DOG/go-sqlmock"
)

func TestOperationUpdateGuardsStateAndReceiptIdentity(t *testing.T) {
	const guardedUpdate = `UPDATE operation_requests SET status=$2,resource_id=$3,error_code=$4,updated_at=$5,result=$6::jsonb WHERE id=$1 AND (status=ANY($7::text[]) OR ($8 AND status=$2 AND resource_id=$3 AND error_code=$4 AND result=$6::jsonb))`
	for _, status := range []string{"RUNNING", "COMPLETED", "FAILED", "INTERRUPTED"} {
		for _, rows := range []int64{0, 1} {
			t.Run(status+string(rune('0'+rows)), func(t *testing.T) {
				d, m := newTestDB(t)
				s := NewOperationStore(d)
				now := time.Now().UTC()
				sources := `{"QUEUED","RUNNING"}`
				if status == "RUNNING" {
					sources = `{"QUEUED"}`
				}
				m.ExpectExec(regexp.QuoteMeta(guardedUpdate)).WithArgs("job", status, "resource", "CODE", now, `{"ok":true}`, sources, status != "RUNNING").WillReturnResult(sqlmock.NewResult(0, rows))
				err := s.Update(context.Background(), operations.Operation{ID: "job", Status: status, ResourceID: "resource", ErrorCode: "CODE", UpdatedAt: now, Result: []byte(`{"ok":true}`)})
				if rows == 0 {
					if operations.PublicError(err).Code != "OPERATION_STATE_CONFLICT" {
						t.Fatal(err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				if err := m.ExpectationsWereMet(); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
	d, m := newTestDB(t)
	if err := NewOperationStore(d).Update(context.Background(), operations.Operation{Status: "completed"}); operations.PublicError(err).Code != "OPERATION_STATE_CONFLICT" {
		t.Fatal(err)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestBatchItemCompletionCommitsCountersAndResultTogether(t *testing.T) {
	tests := []struct {
		name, itemStatus, stop, expected                                    string
		queued, running, succeeded, failed, skipped, cancelled, interrupted int
	}{
		{name: "success", itemStatus: "succeeded", succeeded: 1, expected: "completed"},
		{name: "partial", itemStatus: "failed", succeeded: 1, failed: 1, expected: "partial"},
		{name: "skipped", itemStatus: "skipped", skipped: 1, expected: "completed"},
		{name: "first cancellation", itemStatus: "interrupted", stop: "cancelled", interrupted: 1, expected: "cancelled"},
		{name: "more queued", itemStatus: "failed", failed: 1, queued: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d, m := newTestDB(t)
			m.ExpectBegin()
			m.ExpectExec("SELECT id FROM storage_budget WHERE id FOR UPDATE").WillReturnResult(sqlmock.NewResult(0, 1))
			m.ExpectQuery("SELECT status FROM analysis_job_items .+ FOR UPDATE").WithArgs("job", 0).WillReturnRows(sqlmock.NewRows([]string{"status"}).AddRow("running"))
			m.ExpectExec("UPDATE analysis_job_items SET status").WithArgs("job", 0, tc.itemStatus, "CODE", false).WillReturnResult(sqlmock.NewResult(0, 1))
			m.ExpectQuery("UPDATE analysis_jobs SET queued=queued-.+ RETURNING "+jobColumns).WithArgs("job", "running", tc.itemStatus).WillReturnRows(sqlmock.NewRows([]string{"status", "stop_reason", "queued", "running", "succeeded", "failed", "skipped", "cancelled", "interrupted"}).AddRow("running", tc.stop, tc.queued, tc.running, tc.succeeded, tc.failed, tc.skipped, tc.cancelled, tc.interrupted))
			if tc.expected != "" {
				m.ExpectExec(regexp.QuoteMeta("UPDATE analysis_jobs SET status=$2,finished_at=now(),updated_at=now() WHERE id=$1 AND queued=0 AND running=0")).WithArgs("job", tc.expected).WillReturnResult(sqlmock.NewResult(0, 1))
			}
			m.ExpectCommit()
			if err := NewAnalysisJobStore(d).FinishBatchItem(context.Background(), "job", 0, tc.itemStatus, "CODE", false); err != nil {
				t.Fatal(err)
			}
			if err := m.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBatchItemRejectsTerminalOverwriteAndInvalidResults(t *testing.T) {
	for _, tc := range []struct{ old, next, code string }{
		{"interrupted", "succeeded", "ITEM_TERMINAL"},
		{"succeeded", "failed", "ITEM_TERMINAL"},
		{"running", "running", "INVALID_STATE"},
		{"running", "completed", "INVALID_STATE"},
		{"queued", "partial", "INVALID_STATE"},
	} {
		t.Run(tc.old+"-"+tc.next, func(t *testing.T) {
			d, m := newTestDB(t)
			m.ExpectBegin()
			m.ExpectExec("SELECT id FROM storage_budget").WillReturnResult(sqlmock.NewResult(0, 1))
			m.ExpectQuery("SELECT status FROM analysis_job_items").WithArgs("job", 0).WillReturnRows(sqlmock.NewRows([]string{"status"}).AddRow(tc.old))
			m.ExpectRollback()
			err := NewAnalysisJobStore(d).FinishBatchItem(context.Background(), "job", 0, tc.next, "", false)
			if operations.PublicError(err).Code != tc.code {
				t.Fatal(err)
			}
			if err := m.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLateAnalysisCompletionRollsBackBeforeFindingOrBatchChanges(t *testing.T) {
	d, m := newTestDB(t)
	m.ExpectBegin()
	m.ExpectExec("SELECT id FROM storage_budget").WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectQuery("UPDATE finding_analysis_runs SET status=.+WHERE id=.+AND status='running' RETURNING").WillReturnError(sql.ErrNoRows)
	m.ExpectQuery("SELECT status=.+AND data @>.+FROM finding_analysis_runs WHERE id=").WillReturnRows(sqlmock.NewRows([]string{"same"}).AddRow(false))
	m.ExpectRollback()
	err := NewLearningStore(d).FinishAnalysis(context.Background(), model.AnalysisRun{ID: "run", Status: "succeeded", BatchJobID: "job"})
	if operations.PublicError(err).Code != "ANALYSIS_STATE_CONFLICT" {
		t.Fatal(err)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

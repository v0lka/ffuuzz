package db

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
)

// Completion is fenced by both attempt identity and expected running state.
func TestReproductionCompletionRejectsSupersededAttempt(t *testing.T) {
	db, mock := newTestDB(t)
	store := NewFindingStore(db, zerolog.Nop())
	attempt := model.ReproductionAttempt{ID: "old-attempt", FindingID: "finding", Status: model.ReproduceConfirmed}
	mock.ExpectExec(regexp.QuoteMeta(`UPDATE findings SET reproduce_status=$3,reproduce_result=$4
 WHERE id=$1 AND reproduce_attempt_id=$2 AND (reproduce_status='RUNNING' OR (reproduce_status=$3 AND reproduce_result=$4::jsonb))`)).WithArgs("finding", "old-attempt", "CONFIRMED", sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 0))
	if err := store.CompleteReproduction(context.Background(), attempt); !errors.Is(err, model.ErrReproductionConflict) {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// One transaction publishes final counters and terminal state; lost acknowledgements are idempotent.
func TestCampaignRunCompletionIsAtomicAndIdempotent(t *testing.T) {
	for _, alreadyTerminal := range []bool{false, true} {
		t.Run(map[bool]string{false: "complete", true: "retry"}[alreadyTerminal], func(t *testing.T) {
			db, mock := newTestDB(t)
			store := NewCampaignStore(db, zerolog.Nop())
			mock.ExpectBegin()
			mock.ExpectExec("SELECT id FROM storage_budget WHERE id FOR UPDATE").WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectQuery("SELECT campaign_id FROM campaign_runs").WithArgs("run").WillReturnRows(sqlmock.NewRows([]string{"campaign_id"}).AddRow("campaign"))
			mock.ExpectQuery("SELECT active_run_id FROM campaigns.*FOR UPDATE").WithArgs("campaign").WillReturnRows(sqlmock.NewRows([]string{"active_run_id"}).AddRow("run"))
			status := model.CampaignRunning
			if alreadyTerminal {
				status = model.CampaignFinished
			}
			mock.ExpectQuery("SELECT status FROM campaign_runs.*FOR UPDATE").WithArgs("run").WillReturnRows(sqlmock.NewRows([]string{"status"}).AddRow(status))
			if alreadyTerminal {
				mock.ExpectQuery("SELECT status=.+execution_stats=.+completion_reason=").WithArgs("run", model.CampaignFinished, sqlmock.AnyArg(), "COMPLETED").WillReturnRows(sqlmock.NewRows([]string{"matches"}).AddRow(true))
			} else {
				mock.ExpectExec("UPDATE campaign_runs SET status").WithArgs(model.CampaignFinished, sqlmock.AnyArg(), sqlmock.AnyArg(), "COMPLETED", "run").WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectExec("UPDATE campaigns SET status").WithArgs(model.CampaignFinished, sqlmock.AnyArg(), sqlmock.AnyArg(), "campaign", "run").WillReturnResult(sqlmock.NewResult(0, 1))
			}
			mock.ExpectCommit()
			if err := store.CompleteRun(context.Background(), "run", model.CampaignFinished, model.ExecutionStats{Available: true, TasksCompleted: 1}, "COMPLETED"); err != nil {
				t.Fatal(err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCampaignRunCompletionRollsBackPartialProjection(t *testing.T) {
	db, mock := newTestDB(t)
	store := NewCampaignStore(db, zerolog.Nop())
	mock.ExpectBegin()
	mock.ExpectExec("SELECT id FROM storage_budget").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("SELECT campaign_id FROM campaign_runs").WillReturnRows(sqlmock.NewRows([]string{"campaign_id"}).AddRow("campaign"))
	mock.ExpectQuery("SELECT active_run_id FROM campaigns").WillReturnRows(sqlmock.NewRows([]string{"active_run_id"}).AddRow("run"))
	mock.ExpectQuery("SELECT status FROM campaign_runs").WillReturnRows(sqlmock.NewRows([]string{"status"}).AddRow("RUNNING"))
	mock.ExpectExec("UPDATE campaign_runs").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE campaigns").WillReturnError(errors.New("database interrupted"))
	mock.ExpectRollback()
	if err := store.CompleteRun(context.Background(), "run", model.CampaignFinished, model.ExecutionStats{}, ""); err == nil {
		t.Fatal("partial completion acknowledged")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCampaignRunWireNeverExposesPrivateConfiguration(t *testing.T) {
	run := model.CampaignRun{ID: "run", Seed: 9223372036854775807, Config: model.CampaignConfig{Target: model.TargetURL{BaseURL: "https://PRIVATE.invalid"}}}
	data, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "PRIVATE") || !strings.Contains(string(data), `"seed":"9223372036854775807"`) {
		t.Fatal(string(data))
	}
}

// A caller cannot mistake a missing/stale run for acknowledged statistics.
func TestRunStatisticsRejectsMissingProjection(t *testing.T) {
	db, mock := newTestDB(t)
	store := NewCampaignStore(db, zerolog.Nop())
	mock.ExpectExec("WITH updated AS").WithArgs(sqlmock.AnyArg(), "run").WillReturnResult(sqlmock.NewResult(0, 0))
	if err := store.UpdateRunExecutionStats(context.Background(), "run", model.ExecutionStats{}); err == nil {
		t.Fatal("missing run acknowledged")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// Admission must roll back the new history row if the parent projection cannot commit.
func TestBeginRunRollsBackParentProjectionFailure(t *testing.T) {
	db, mock := newTestDB(t)
	store := NewCampaignStore(db, zerolog.Nop())
	c := model.Campaign{ID: "campaign", Status: model.CampaignCreated}
	r := model.CampaignRun{ID: "run", CampaignID: c.ID, ConfigVersion: 1, Config: c.Config, RecordingIDs: []string{}}
	config, err := json.Marshal(c.Config)
	if err != nil {
		t.Fatal(err)
	}
	mock.ExpectBegin()
	mock.ExpectExec("SELECT id FROM storage_budget").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("SELECT status FROM campaigns.*FOR UPDATE").WithArgs(c.ID).WillReturnRows(sqlmock.NewRows([]string{"status"}).AddRow(c.Status))
	mock.ExpectQuery("SELECT config FROM campaigns").WithArgs(c.ID, c.Status).WillReturnRows(sqlmock.NewRows([]string{"config"}).AddRow(config))
	mock.ExpectQuery("SELECT recording_id FROM campaign_recordings").WithArgs(c.ID).WillReturnRows(sqlmock.NewRows([]string{"recording_id"}))
	mock.ExpectExec("INSERT INTO campaign_runs").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE campaigns SET status='STARTING'").WillReturnError(errors.New("parent update failed"))
	mock.ExpectRollback()
	if err := store.BeginRun(context.Background(), &c, r); err == nil {
		t.Fatal("partial admission acknowledged")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"ffuuzz/internal/model"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
	"testing"
	"time"
)

func TestCampaignWritesRecheckLockedStatus(t *testing.T) {
	for _, status := range []model.CampaignStatus{model.CampaignCreated, model.CampaignStopped, model.CampaignFinished, model.CampaignFailed, model.CampaignStarting, model.CampaignRunning, model.CampaignStopping, "UNKNOWN", "MISSING"} {
		for _, add := range []bool{false, true} {
			t.Run(string(status)+map[bool]string{true: "/add", false: "/edit"}[add], func(t *testing.T) {
				d, mock := newTestDB(t)
				defer func() { _ = d.Close() }()
				store := NewCampaignStore(d, zerolog.Nop())
				id := "11111111-1111-1111-1111-111111111111"
				mock.ExpectBegin()
				mock.ExpectExec("SELECT id FROM storage_budget WHERE id FOR UPDATE").WillReturnResult(sqlmock.NewResult(0, 1))
				query := mock.ExpectQuery("SELECT status FROM campaigns WHERE id=\\$1 FOR UPDATE").WithArgs(id)
				if status == "MISSING" {
					query.WillReturnError(sql.ErrNoRows)
				} else {
					query.WillReturnRows(sqlmock.NewRows([]string{"status"}).AddRow(string(status)))
				}
				if status.CanEdit() {
					if add {
						mock.ExpectExec("INSERT INTO campaign_recordings").WithArgs(id, "http", "::1", 80, "/path%").WillReturnResult(sqlmock.NewResult(0, 2))
					} else {
						mock.ExpectExec("UPDATE campaigns SET updated_at=\\$2, name=\\$3 WHERE id=\\$1").WithArgs(id, sqlmock.AnyArg(), "updated").WillReturnResult(sqlmock.NewResult(0, 1))
						mock.ExpectExec("DELETE FROM campaign_recordings").WithArgs(id, `{"seed"}`).WillReturnResult(sqlmock.NewResult(0, 1))
						mock.ExpectExec("INSERT INTO campaign_recordings").WithArgs(id, `{"seed"}`).WillReturnResult(sqlmock.NewResult(0, 1))
					}
					mock.ExpectCommit()
				} else {
					mock.ExpectRollback()
				}
				var err error
				if add {
					var n int
					n, err = store.AddRecordingsByFilter(context.Background(), id, "http", "::1", 80, "/path")
					if status.CanEdit() && n != 2 {
						t.Fatal(n)
					}
				} else {
					name, seeds := "updated", []string{"seed"}
					err = store.Update(context.Background(), id, time.Now(), model.CampaignEdit{Name: &name, RecordingIDs: &seeds})
				}
				want := model.ErrCampaignNotEditable
				if status == "MISSING" {
					want = model.ErrCampaignNotFound
				}
				if status.CanEdit() {
					if err != nil {
						t.Fatal(err)
					}
				} else if !errors.Is(err, want) {
					t.Fatalf("got %v want %v", err, want)
				}
				if err := mock.ExpectationsWereMet(); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestCampaignUpdateChecksRevisionAndWritesOnlySelectedFields(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	current := model.CampaignConfig{Limits: model.CampaignLimits{MaxTests: 500}}
	next := model.CampaignConfig{Limits: model.CampaignLimits{MaxTests: 1000}}
	stored, err := json.Marshal(current)
	if err != nil {
		t.Fatal(err)
	}
	currentRevision, err := current.Revision()
	if err != nil {
		t.Fatal(err)
	}
	staleRevision, err := next.Revision()
	if err != nil {
		t.Fatal(err)
	}
	name, clear := "renamed", []string{}
	for _, tc := range []struct {
		name  string
		edit  model.CampaignEdit
		query string
		args  []driver.Value
	}{
		{"name only", model.CampaignEdit{Name: &name}, `UPDATE campaigns SET updated_at=\$2, name=\$3 WHERE id=\$1`, []driver.Value{id, sqlmock.AnyArg(), name}},
		{"clear links", model.CampaignEdit{RecordingIDs: &clear}, `UPDATE campaigns SET updated_at=\$2 WHERE id=\$1`, []driver.Value{id, sqlmock.AnyArg()}},
		{"current revision", model.CampaignEdit{Config: &next, ExpectedConfigRevision: &currentRevision}, `UPDATE campaigns SET updated_at=\$2, config=\$3 WHERE id=\$1`, []driver.Value{id, sqlmock.AnyArg(), sqlmock.AnyArg()}},
		{"stale revision", model.CampaignEdit{Name: &name, Config: &next, ExpectedConfigRevision: &staleRevision}, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newTestDB(t)
			defer func() { _ = db.Close() }()
			mock.ExpectBegin()
			mock.ExpectExec("SELECT id FROM storage_budget WHERE id FOR UPDATE").WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectQuery(`SELECT status FROM campaigns WHERE id=\$1 FOR UPDATE`).WithArgs(id).WillReturnRows(sqlmock.NewRows([]string{"status"}).AddRow("CREATED"))
			if tc.edit.ExpectedConfigRevision != nil {
				mock.ExpectQuery(`SELECT config FROM campaigns WHERE id=\$1`).WithArgs(id).WillReturnRows(sqlmock.NewRows([]string{"config"}).AddRow(stored))
			}
			var want error
			if tc.query != "" {
				mock.ExpectExec(tc.query).WithArgs(tc.args...).WillReturnResult(sqlmock.NewResult(0, 1))
				if tc.edit.RecordingIDs != nil {
					mock.ExpectExec(`DELETE FROM campaign_recordings WHERE campaign_id=\$1 AND NOT`).WithArgs(id, `{}`).WillReturnResult(sqlmock.NewResult(0, 1))
				}
				mock.ExpectCommit()
			} else {
				want = model.ErrCampaignConfigChanged
				mock.ExpectRollback()
			}
			err := NewCampaignStore(db, zerolog.Nop()).Update(context.Background(), id, time.Now(), tc.edit)
			if !errors.Is(err, want) {
				t.Fatalf("got %v, want %v", err, want)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

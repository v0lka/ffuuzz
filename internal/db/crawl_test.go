package db

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/jmoiron/sqlx"
)

func TestCrawlStorePersistsStatusWithoutCredentialConfig(t *testing.T) {
	database, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.Close() }()
	s := NewCrawlStore(sqlx.NewDb(database, "sqlmock"))
	now := time.Now().UTC()
	job := model.CrawlJob{ID: "11111111-1111-1111-1111-111111111111", TargetURL: "https://example.test/app/", Mode: "http", Status: model.CrawlQueued, CreatedAt: now, UpdatedAt: now, RecordingIDs: []string{}}
	mock.ExpectExec("INSERT INTO crawl_jobs").WithArgs(job.ID, job.Status, now, now, sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
	if err := s.Create(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job.Status = model.CrawlFinished
	mock.ExpectExec("UPDATE crawl_jobs SET status").WithArgs(job.ID, job.Status, now, sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
	if err := s.Update(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(job)
	mock.ExpectQuery("SELECT jsonb_set").WithArgs(job.ID).WillReturnRows(sqlmock.NewRows([]string{"snapshot"}).AddRow(data))
	got, err := s.GetByID(context.Background(), job.ID)
	if err != nil || got.Status != model.CrawlFinished {
		t.Fatalf("%+v %v", got, err)
	}
	mock.ExpectExec("UPDATE crawl_jobs SET status='FAILED'").WillReturnResult(sqlmock.NewResult(0, 2))
	if err := s.RecoverInterrupted(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

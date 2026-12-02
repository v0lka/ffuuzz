package db

import (
	"context"
	"errors"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
	"testing"
)

func TestSummaryCounts(t *testing.T) {
	db, mock := newTestDB(t)
	recordings := NewRecordingStore(db, zerolog.Nop())
	campaigns := NewCampaignStore(db, zerolog.Nop())
	findings := NewFindingStore(db, zerolog.Nop())
	ctx := context.Background()
	for _, item := range []struct {
		query string
		count func() (int64, error)
	}{
		{`SELECT COUNT\(\*\) FROM recordings`, func() (int64, error) { return recordings.Count(ctx) }},
		{`SELECT COUNT\(\*\) FROM campaigns$`, func() (int64, error) { return campaigns.Count(ctx, "") }},
		{`SELECT COUNT\(\*\) FROM findings`, func() (int64, error) { return findings.Count(ctx) }},
	} {
		mock.ExpectQuery(item.query).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(123))
		if count, err := item.count(); err != nil || count != 123 {
			t.Fatalf("count=%d err=%v", count, err)
		}
	}
	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM campaigns WHERE status = \$1`).WithArgs("RUNNING").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(51))
	if count, err := campaigns.Count(ctx, "RUNNING"); err != nil || count != 51 {
		t.Fatalf("active=%d err=%v", count, err)
	}
	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM recordings`).WillReturnError(errors.New("unavailable"))
	if _, err := recordings.Count(ctx); err == nil {
		t.Fatal("missing count error")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestAnalysisCoverageCountsWithoutLoadingFindings(t *testing.T) {
	db, mock := newTestDB(t)
	store := NewFindingStore(db, zerolog.Nop())
	mock.ExpectQuery(`SELECT COUNT\(\*\) FILTER .* WHERE campaign_id = \$1`).WithArgs("campaign-id").WillReturnRows(sqlmock.NewRows([]string{"analyzed", "total"}).AddRow(123, 205))
	analyzed, total, err := store.CountAnalysis(context.Background(), "campaign-id")
	if err != nil || analyzed != 123 || total != 205 {
		t.Fatalf("coverage: %d/%d %v", analyzed, total, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

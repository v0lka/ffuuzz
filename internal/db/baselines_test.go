package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/DATA-DOG/go-sqlmock"
)

func databaseBaseline() model.BaselineSnapshot {
	now := time.Now().UTC()
	return model.BaselineSnapshot{SchemaVersion: 1, Source: "live_control", CampaignID: "11111111-1111-1111-1111-111111111111", RequestKey: strings.Repeat("a", 64), TargetHash: strings.Repeat("b", 64), ContextHash: strings.Repeat("c", 64), PrefixLength: 1, MeasuredAt: now, ExpiresAt: now.Add(time.Minute), Quality: "ready", SampleCount: 3, StatusCodes: []int{200}, LatencyMs: &model.BaselineMetric{}, ResponseSize: &model.BaselineMetric{}}
}

func TestBaselineStorePersistenceReadPaginationAndStaleWrite(t *testing.T) {
	database, mock := newTestDB(t)
	store := NewBaselineStore(database)
	snapshot := databaseBaseline()
	data, _ := json.Marshal(snapshot)
	mock.ExpectExec("INSERT INTO baseline_snapshots.*WHERE baseline_snapshots.measured_at_ns <= EXCLUDED.measured_at_ns").WithArgs(snapshot.CampaignID, snapshot.RequestKey, snapshot.MeasuredAt, snapshot.MeasuredAt.UnixNano(), snapshot.ExpiresAt, data).WillReturnResult(sqlmock.NewResult(0, 1))
	accepted, err := store.Save(context.Background(), snapshot)
	if err != nil || !accepted {
		t.Fatal(accepted, err)
	}
	mock.ExpectExec("INSERT INTO baseline_snapshots").WillReturnResult(sqlmock.NewResult(0, 0))
	accepted, err = store.Save(context.Background(), snapshot)
	if err != nil || accepted {
		t.Fatal("stale write accepted", accepted, err)
	}
	mock.ExpectQuery("SELECT snapshot FROM baseline_snapshots WHERE campaign_id = \\$1 AND request_key = \\$2").WithArgs(snapshot.CampaignID, snapshot.RequestKey).WillReturnRows(sqlmock.NewRows([]string{"snapshot"}).AddRow(data))
	got, err := NewBaselineStore(database).Get(context.Background(), snapshot.CampaignID, snapshot.RequestKey)
	if err != nil || got == nil || !got.MeasuredAt.Equal(snapshot.MeasuredAt) || got.SampleCount != 3 {
		t.Fatal(got, err)
	}
	mock.ExpectQuery("SELECT snapshot FROM baseline_snapshots.*ORDER BY measured_at DESC, request_key LIMIT \\$2 OFFSET \\$3").WithArgs(snapshot.CampaignID, 10, 20).WillReturnRows(sqlmock.NewRows([]string{"snapshot"}).AddRow(data))
	rows, err := store.List(context.Background(), snapshot.CampaignID, 10, 20)
	if err != nil || len(rows) != 1 || rows[0].RequestKey != snapshot.RequestKey {
		t.Fatal(rows, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestBaselineStoreErrorsAndCorruptRecordsAreNotMeasurements(t *testing.T) {
	database, mock := newTestDB(t)
	store := NewBaselineStore(database)
	snapshot := databaseBaseline()
	failure := errors.New("database offline")
	mock.ExpectExec("INSERT INTO baseline_snapshots").WillReturnError(failure)
	if _, err := store.Save(context.Background(), snapshot); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	mock.ExpectQuery("SELECT snapshot").WillReturnError(sql.ErrNoRows)
	if got, err := store.Get(context.Background(), snapshot.CampaignID, snapshot.RequestKey); err != nil || got != nil {
		t.Fatal(got, err)
	}
	for _, raw := range []string{`{invalid`, `{}`, strings.Repeat("x", 65537)} {
		mock.ExpectQuery("SELECT snapshot").WillReturnRows(sqlmock.NewRows([]string{"snapshot"}).AddRow([]byte(raw)))
		if _, err := store.Get(context.Background(), snapshot.CampaignID, snapshot.RequestKey); err == nil {
			t.Fatal("corrupt record accepted")
		}
	}
	snapshot.CampaignID = "other-campaign"
	data, _ := json.Marshal(snapshot)
	mock.ExpectQuery("SELECT snapshot").WillReturnRows(sqlmock.NewRows([]string{"snapshot"}).AddRow(data))
	if _, err := store.Get(context.Background(), "original-campaign", snapshot.RequestKey); err == nil {
		t.Fatal("cross-campaign snapshot accepted")
	}
	if _, err := store.List(context.Background(), snapshot.CampaignID, 51, 0); err == nil {
		t.Fatal("unbounded pagination accepted")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// The existing JSONB column stores the extended profile without a migration.
func TestBaselineStoreStatisticalProfileRoundTripAndValidation(t *testing.T) {
	database, mock := newTestDB(t)
	store := NewBaselineStore(database)
	snapshot := databaseBaseline()
	p90, p99 := 0.0, 0.0
	snapshot.LatencyMs.P90, snapshot.LatencyMs.P99 = &p90, &p99
	snapshot.ResponseSize.P90, snapshot.ResponseSize.P99 = &p90, &p99
	snapshot.StatisticsVersion = model.BaselineStatisticsVersion
	snapshot.StatusDistribution = []model.BaselineStatusFrequency{{StatusCode: 200, Count: 3}}
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	mock.ExpectExec("INSERT INTO baseline_snapshots").WithArgs(snapshot.CampaignID, snapshot.RequestKey, snapshot.MeasuredAt, snapshot.MeasuredAt.UnixNano(), snapshot.ExpiresAt, data).WillReturnResult(sqlmock.NewResult(0, 1))
	if accepted, err := store.Save(context.Background(), snapshot); err != nil || !accepted {
		t.Fatal(accepted, err)
	}
	mock.ExpectQuery("SELECT snapshot").WillReturnRows(sqlmock.NewRows([]string{"snapshot"}).AddRow(data))
	read, err := NewBaselineStore(database).Get(context.Background(), snapshot.CampaignID, snapshot.RequestKey)
	if err != nil || read == nil || read.StatisticsVersion != 1 || read.LatencyMs.P90 == nil || *read.LatencyMs.P90 != 0 || read.StatusDistribution[0].Count != 3 {
		t.Fatal(read, err)
	}
	// A damaged distribution cannot masquerade as a valid measured profile.
	snapshot.StatusDistribution[0].Count = 2
	data, _ = json.Marshal(snapshot)
	mock.ExpectQuery("SELECT snapshot").WillReturnRows(sqlmock.NewRows([]string{"snapshot"}).AddRow(data))
	if _, err := store.Get(context.Background(), snapshot.CampaignID, snapshot.RequestKey); err == nil {
		t.Fatal("corrupt profile accepted on read")
	}
	if _, err := store.Save(context.Background(), snapshot); err == nil {
		t.Fatal("corrupt profile accepted on write")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

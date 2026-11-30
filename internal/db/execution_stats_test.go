package db

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"ffuuzz/internal/model"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
)

func TestExecutionStatsPersistenceAndRead(t *testing.T) {
	database, mock := newTestDB(t)
	store := NewCampaignStore(database, zerolog.Nop())
	stats := model.ExecutionStats{Available: true, TasksAttempted: 4, TasksFailed: 1, MutationsSkipped: 2, RequestsAttempted: 26, RequestsSent: 25, RequestsUnsent: 1, RequestErrors: 2}
	stats.Corpus = model.CorpusStats{Available: true, Closed: true, Sessions: 10000, SnapshotBytes: 32000000, CacheLimitBytes: 8192, PeakCachedBytes: 8190, Loads: 40, CacheHits: 50, Waits: 3}
	stats.Artifacts = model.ArtifactPipelineStats{Available: true, Closed: true, LimitFiles: 16, LimitBytes: 16 << 20, Accepted: 7, Published: 6, Failed: 1, PeakPending: 3, PeakPendingBytes: 10000, Waits: 2, Batches: 4, PeakBatch: 3}
	data, err := json.Marshal(stats)
	if err != nil {
		t.Fatal(err)
	}
	mock.ExpectExec("UPDATE campaigns SET execution_stats").WithArgs(data, sqlmock.AnyArg(), "campaign").WillReturnResult(sqlmock.NewResult(0, 1))
	if err := store.UpdateExecutionStats(context.Background(), "campaign", stats); err != nil {
		t.Fatal(err)
	}
	mock.ExpectQuery("SELECT .+execution_stats.*FROM campaigns WHERE id").WithArgs("campaign").WillReturnRows(sqlmock.NewRows([]string{"id", "config", "execution_stats"}).AddRow("campaign", []byte("{}"), data))
	campaign, err := store.GetByID(context.Background(), "campaign")
	if err != nil {
		t.Fatal(err)
	}
	if campaign == nil || campaign.Execution != stats {
		t.Fatalf("lost counters on read: %+v", campaign)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestExecutionStatsPersistenceFailureIsReturned(t *testing.T) {
	database, mock := newTestDB(t)
	store := NewCampaignStore(database, zerolog.Nop())
	want := errors.New("database unavailable")
	mock.ExpectExec("UPDATE campaigns SET execution_stats").WillReturnError(want)
	if err := store.UpdateExecutionStats(context.Background(), "campaign", model.ExecutionStats{}); !errors.Is(err, want) {
		t.Fatalf("lost persistence error: %v", err)
	}
}

func TestLegacyCampaignHasUnavailableExecutionStats(t *testing.T) {
	campaign, err := (campaignRow{Config: []byte("{}"), ExecutionStats: []byte("{}")}).toModel(zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	if campaign.Execution.Available {
		t.Fatal("legacy counters must not be presented as measured zeros")
	}
}

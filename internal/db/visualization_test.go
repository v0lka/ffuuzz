package db

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
)

func TestVisualizationSurvivesCampaignPersistence(t *testing.T) {
	database, mock := newTestDB(t)
	store := NewCampaignStore(database, zerolog.Nop())
	stats := model.ExecutionStats{Available: true, Visualization: &model.CampaignVisualization{Version: 1, Available: true, RunStartedAt: time.Unix(100, 0).UTC(), TestsTotal: 4, Endpoints: []model.EndpointCoverage{{Method: "POST", Path: "/items/{_}", RequestsSent: 4, MutationsApplied: 3}}}}
	data, _ := json.Marshal(stats)
	mock.ExpectExec("UPDATE campaigns SET execution_stats").WithArgs(data, sqlmock.AnyArg(), "campaign").WillReturnResult(sqlmock.NewResult(0, 1))
	if err := store.UpdateExecutionStats(context.Background(), "campaign", stats); err != nil {
		t.Fatal(err)
	}
	mock.ExpectQuery("SELECT .+execution_stats.*FROM campaigns WHERE id").WithArgs("campaign").WillReturnRows(sqlmock.NewRows([]string{"id", "config", "execution_stats"}).AddRow("campaign", []byte("{}"), data))
	got, err := store.GetByID(context.Background(), "campaign")
	if err != nil || !reflect.DeepEqual(got.Execution, stats) {
		t.Fatalf("lost visualization: %v %+v", err, got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestFindingTimelineProjectsOnlyBoundedMetadata(t *testing.T) {
	database, mock := newTestDB(t)
	store := NewFindingStore(database, zerolog.Nop())
	mock.ExpectQuery("SELECT id, created_at, type, status, severity,.*left\\(method,32\\).*FROM findings WHERE campaign_id=\\$1 ORDER BY created_at DESC, id DESC LIMIT \\$2 OFFSET \\$3").WithArgs("campaign", 2, 4).WillReturnRows(sqlmock.NewRows([]string{"id", "created_at", "type", "status", "severity", "method", "endpoint", "mutation_type"}).AddRow("finding", time.Unix(100, 0), "SERVER_ERROR", "CONFIRMED", "HIGH", "GET", "/items", "param:value"))
	items, err := store.ListTimeline(context.Background(), "campaign", 2, 4)
	if err != nil || len(items) != 1 || items[0].MutationType != "param:value" {
		t.Fatalf("timeline: %v %+v", err, items)
	}
	for _, input := range [][2]int{{0, 0}, {51, 0}, {1, -1}, {1, 1000001}} {
		if _, err := store.ListTimeline(context.Background(), "campaign", input[0], input[1]); err == nil {
			t.Fatal("unbounded pagination accepted")
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

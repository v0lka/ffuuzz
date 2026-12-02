package db

import (
	"context"
	"encoding/json"
	"testing"

	"ffuuzz/internal/model"
	"github.com/DATA-DOG/go-sqlmock"
)

func TestResponseClusterStoreAtomicInsertAndSafePage(t *testing.T) {
	d, m := newTestDB(t)
	s := NewResponseClusterStore(d)
	r := model.ResponseClusterRun{ID: "run", CampaignID: "campaign", Selected: 1, Excluded: 1}
	m.ExpectExec("INSERT INTO response_cluster_runs").WithArgs(r.ID, r.CampaignID, r.CreatedAt, sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
	if err := s.SaveResponseClusters(context.Background(), r, []model.ResponseClusterItem{{FindingID: "finding", State: "missing"}}); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(r)
	m.ExpectQuery("SELECT data->'summary'").WithArgs("campaign", 50, 0).WillReturnRows(sqlmock.NewRows([]string{"data"}).AddRow(b))
	rows, err := s.ListResponseClusters(context.Background(), "campaign", 50, 0)
	if err != nil || len(rows) != 1 || rows[0].ID != r.ID {
		t.Fatal(rows, err)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

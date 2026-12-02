package db

import (
	"context"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
)

// Persisted JSON must satisfy the decoding contract on both detail and list reads.
func TestCampaignReadsRejectInvalidSavedConfig(t *testing.T) {
	for _, config := range []string{"", "null", "[]", "{", `{"mutations":{"intensity":"wrong-type"}}`} {
		for _, list := range []bool{false, true} {
			t.Run(config+map[bool]string{false: "/detail", true: "/list"}[list], func(t *testing.T) {
				database, mock := newTestDB(t)
				store := NewCampaignStore(database, zerolog.Nop())
				query := mock.ExpectQuery("SELECT .+FROM campaigns")
				if list {
					query.WithArgs(50, 0)
				} else {
					query.WithArgs("campaign")
				}
				query.WillReturnRows(sqlmock.NewRows([]string{"id", "config"}).AddRow("campaign", []byte(config)))
				if list {
					if rows, err := store.List(context.Background(), "", 50, 0); err == nil || rows != nil {
						t.Fatal("list accepted invalid saved config", rows, err)
					}
				} else if row, err := store.GetByID(context.Background(), "campaign"); err == nil || row != nil {
					t.Fatal("detail accepted invalid saved config", row, err)
				}
				if err := mock.ExpectationsWereMet(); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

// Optional damaged counters cannot advertise partially decoded measurements.
func TestCampaignInvalidMeasurementsBecomeUnavailable(t *testing.T) {
	row, err := (campaignRow{Config: []byte("{}"), ExecutionStats: []byte(`{"available":true,"requests_sent":"wrong-type"}`)}).toModel(zerolog.Nop())
	if err != nil || row.Execution.Available || row.Execution.RequestsSent != 0 {
		t.Fatal("partial measurements were exposed", row.Execution, err)
	}
}

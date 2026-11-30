package db

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/jmoiron/sqlx"
)

func TestReadRouterUsesCaughtUpReplicaAndFallsBack(t *testing.T) {
	for _, state := range []string{"caught_up", "lagging_or_promoted", "replica_error", "primary_probe_error", "cancelled"} {
		t.Run(state, func(t *testing.T) {
			primaryDB, primary, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = primaryDB.Close() }()
			replicaDB, replica, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = replicaDB.Close() }()
			r := &readRouter{primary: sqlx.NewDb(primaryDB, "sqlmock"), replica: sqlx.NewDb(replicaDB, "sqlmock"), identity: "same-instance"}
			ctx := context.Background()
			if state == "cancelled" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			} else {
				probe := primary.ExpectQuery("SELECT pg_current_wal_lsn")
				if state == "primary_probe_error" {
					probe.WillReturnError(errors.New("unavailable"))
				} else {
					probe.WillReturnRows(sqlmock.NewRows([]string{"lsn"}).AddRow("0/1234"))
					check := replica.ExpectQuery("SELECT pg_is_in_recovery").WithArgs("same-instance", "0/1234")
					if state == "replica_error" {
						check.WillReturnError(errors.New("unavailable"))
					} else {
						check.WillReturnRows(sqlmock.NewRows([]string{"ready"}).AddRow(state == "caught_up"))
					}
				}
			}
			got := r.selectDB(ctx)
			if (got == r.replica) != (state == "caught_up") {
				t.Fatal("read used a stale/unavailable database")
			}
			if err := primary.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
			if err := replica.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A successful freshness probe does not guarantee the following query succeeds.
func TestReplicaReadFailureRetriesOnPrimary(t *testing.T) {
	for _, selectMany := range []bool{false, true} {
		t.Run(map[bool]string{false: "get", true: "select"}[selectMany], func(t *testing.T) {
			primaryDB, primary, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = primaryDB.Close() }()
			replicaDB, replica, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = replicaDB.Close() }()
			router := &readRouter{primary: sqlx.NewDb(primaryDB, "sqlmock"), replica: sqlx.NewDb(replicaDB, "sqlmock"), identity: "same-instance"}
			store := &FindingStore{db: router.primary, router: router}
			primary.ExpectQuery("SELECT pg_current_wal_lsn").WillReturnRows(sqlmock.NewRows([]string{"lsn"}).AddRow("0/1234"))
			replica.ExpectQuery("SELECT pg_is_in_recovery").WithArgs("same-instance", "0/1234").WillReturnRows(sqlmock.NewRows([]string{"ready"}).AddRow(true))
			replica.ExpectQuery("SELECT value FROM fixture").WillReturnError(errors.New("standby disconnected after probe"))
			primary.ExpectQuery("SELECT value FROM fixture").WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(42))
			if selectMany {
				var values []int
				if err := store.readSelect(context.Background(), &values, "SELECT value FROM fixture"); err != nil || len(values) != 1 || values[0] != 42 {
					t.Fatal("list fallback failed", values, err)
				}
			} else {
				var value int
				if err := store.readGet(context.Background(), &value, "SELECT value FROM fixture"); err != nil || value != 42 {
					t.Fatal("scalar fallback failed", value, err)
				}
			}
			if err := primary.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
			if err := replica.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

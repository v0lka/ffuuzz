package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestStorageUsageIncludesIndependentBudgets(t *testing.T) {
	database, mock := newTestDB(t)
	mock.ExpectQuery(`FROM storage_budget s CROSS JOIN control_budget c CROSS JOIN run_control_budget r`).
		WillReturnRows(sqlmock.NewRows([]string{
			"used_bytes", "used_rows", "max_bytes", "max_rows",
			"control_operations.used_bytes", "control_operations.used_rows", "control_operations.max_bytes", "control_operations.max_rows",
			"run_controls.used_rows", "run_controls.max_rows",
		}).AddRow(100, 2, 1000, 20, 30, 4, 300, 40, 5, 50))
	usage, err := (&Database{DB: database}).StorageUsage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(usage)
	if err != nil {
		t.Fatal(err)
	}
	// Existing fields stay flat; independent lanes cannot overwrite their values.
	want := `{"logical_bytes":100,"rows":2,"max_logical_bytes":1000,"max_rows":20,"control_operations":{"logical_bytes":30,"rows":4,"max_logical_bytes":300,"max_rows":40},"run_controls":{"rows":5,"max_rows":50}}`
	if string(raw) != want {
		t.Fatalf("usage = %s, want %s", raw, want)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestStorageUsageRejectsMissingBudget(t *testing.T) {
	database, mock := newTestDB(t)
	mock.ExpectQuery(`FROM storage_budget s CROSS JOIN control_budget c CROSS JOIN run_control_budget r`).
		WillReturnRows(sqlmock.NewRows([]string{"used_bytes", "used_rows", "max_bytes", "max_rows"}))
	if _, err := (&Database{DB: database}).StorageUsage(context.Background()); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("missing budget was reported as available", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

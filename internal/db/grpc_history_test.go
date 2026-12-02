package db

import (
	"context"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

// Conflicting versions must not silently attach the latest schema to a capture.
func TestGRPCSchemaLookupRefusesAmbiguity(t *testing.T) {
	for _, ids := range [][]string{nil, {"one", "two"}} {
		database, mock := newTestDB(t)
		rows := sqlmock.NewRows([]string{"id"})
		for _, id := range ids {
			rows.AddRow(id)
		}
		mock.ExpectQuery("SELECT id FROM grpc_schemas").WithArgs("/example.S/Call").WillReturnRows(rows)
		got, err := NewGRPCSchemaStore(database).FindByMethod(context.Background(), "/example.S/Call")
		if err != nil || got != nil {
			t.Fatal(got, err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	}
}

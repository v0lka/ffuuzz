package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"ffuuzz/internal/grpcschema"
)

func TestGRPCSchemaStoreRoundTripAndRetry(t *testing.T) {
	schema, err := grpcschema.Compile(context.Background(), grpcschema.Input{Files: []grpcschema.Source{{Name: "api.proto", Content: `syntax="proto3"; message E{} service S{rpc Call(E)returns(E);}`}}})
	if err != nil {
		t.Fatal(err)
	}
	database, mock := newTestDB(t)
	store := NewGRPCSchemaStore(database)
	catalog, _ := json.Marshal(schema)
	for _, created := range []int64{1, 0} {
		mock.ExpectExec("INSERT INTO grpc_schemas").WithArgs(schema.ID, schema.Digest, schema.DescriptorSet, string(catalog), schema.CreatedAt).WillReturnResult(sqlmock.NewResult(0, created))
		mock.ExpectQuery("SELECT id,digest,descriptor_set,catalog,created_at FROM grpc_schemas").WithArgs(schema.ID).WillReturnRows(sqlmock.NewRows([]string{"id", "digest", "descriptor_set", "catalog", "created_at"}).AddRow(schema.ID, schema.Digest, schema.DescriptorSet, catalog, schema.CreatedAt))
		got, fresh, err := store.Save(context.Background(), schema)
		if err != nil || fresh != (created == 1) || string(got.DescriptorSet) != string(schema.DescriptorSet) || got.Methods[0] != schema.Methods[0] {
			t.Fatal(got, fresh, err)
		}
	}
	mock.ExpectQuery("SELECT id,digest,descriptor_set,catalog,created_at FROM grpc_schemas").WithArgs(schema.ID).WillReturnError(sql.ErrNoRows)
	if got, err := store.GetByID(context.Background(), schema.ID); err != nil || got != nil {
		t.Fatal(got, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

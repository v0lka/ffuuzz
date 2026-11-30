package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/jmoiron/sqlx"

	"ffuuzz/internal/model"
)

// Immutable, content-addressed schemas are independent of HTTP recordings.
type GRPCSchemaStore struct{ db *sqlx.DB }

func NewGRPCSchemaStore(database *sqlx.DB) *GRPCSchemaStore { return &GRPCSchemaStore{db: database} }

func (s *GRPCSchemaStore) Save(ctx context.Context, schema *model.GRPCSchema) (_ *model.GRPCSchema, _ bool, storageErr error) {
	defer normalizeStorageError(&storageErr)
	catalog, err := json.Marshal(schema)
	if err != nil {
		return nil, false, err
	}
	result, err := s.db.ExecContext(ctx, `INSERT INTO grpc_schemas(id,digest,descriptor_set,catalog,created_at) VALUES($1,$2,$3,$4::jsonb,$5) ON CONFLICT(digest) DO NOTHING`, schema.ID, schema.Digest, schema.DescriptorSet, string(catalog), schema.CreatedAt)
	if err != nil {
		return nil, false, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return nil, false, err
	}
	// Return the original timestamp and descriptor when a retry finds a duplicate.
	stored, err := s.GetByID(ctx, schema.ID)
	if err == nil && stored == nil {
		return nil, false, errors.New("gRPC schema unavailable after save")
	}
	return stored, count == 1, err
}

func (s *GRPCSchemaStore) GetByID(ctx context.Context, id string) (_ *model.GRPCSchema, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var row struct {
		ID         string    `db:"id"`
		Digest     string    `db:"digest"`
		Descriptor []byte    `db:"descriptor_set"`
		Catalog    []byte    `db:"catalog"`
		CreatedAt  time.Time `db:"created_at"`
	}
	err := s.db.GetContext(ctx, &row, `SELECT id,digest,descriptor_set,catalog,created_at FROM grpc_schemas WHERE id=$1`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var schema model.GRPCSchema
	if err := json.Unmarshal(row.Catalog, &schema); err != nil {
		return nil, err
	}
	schema.ID, schema.Digest, schema.CreatedAt, schema.DescriptorSet = row.ID, row.Digest, row.CreatedAt, row.Descriptor
	return &schema, nil
}

package db

import (
	"context"
	"database/sql"
	"errors"

	"github.com/jmoiron/sqlx"

	"ffuuzz/internal/model"
)

// Only reserved control connections serve cancellation and reconciliation.
type RunControlStore struct{ db *sqlx.DB }

// Private maintenance metadata is excluded from the stable Stop receipt model.
const runControlColumns = `id,kind,resource_id,run_id,cancel_requested,closed,created_at`

func (d *Database) NewRunControlStore() *RunControlStore { return &RunControlStore{db: d.controlDB()} }
func (s *RunControlStore) Request(ctx context.Context, kind, resource, run string) (*model.RunControl, error) {
	var r model.RunControl
	// Constant-size updates succeed at every retained-data and journal quota boundary.
	err := s.db.GetContext(ctx, &r, `UPDATE run_controls SET cancel_requested=cancel_requested OR NOT closed
 WHERE kind=$1 AND resource_id=$2 AND run_id=$3 RETURNING `+runControlColumns, kind, resource, run)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &r, err
}
func (s *RunControlStore) Get(ctx context.Context, id string) (*model.RunControl, error) {
	var r model.RunControl
	err := s.db.GetContext(ctx, &r, `SELECT `+runControlColumns+` FROM run_controls WHERE id=$1`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &r, err
}

// Preparation checks the reservation without confusing Start and Stop receipt IDs.
func (s *RunControlStore) ForRun(ctx context.Context, kind, resource, run string) (*model.RunControl, error) {
	var r model.RunControl
	err := s.db.GetContext(ctx, &r, `SELECT `+runControlColumns+` FROM run_controls WHERE kind=$1 AND resource_id=$2 AND run_id=$3`, kind, resource, run)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &r, err
}
func (s *RunControlStore) Pending(ctx context.Context) ([]model.RunControl, error) {
	rows := []model.RunControl{}
	// A single runtime admits at most bounded HTTP/gRPC/crawl concurrency.
	err := s.db.SelectContext(ctx, &rows, `SELECT `+runControlColumns+` FROM run_controls WHERE cancel_requested AND NOT closed ORDER BY created_at,id LIMIT 128`)
	return rows, err
}

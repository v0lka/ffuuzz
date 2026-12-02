package db

import (
	"context"
	"errors"
	"fmt"

	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"
)

// Fixed SQL shapes bound server statements independently of user input or IDs.
const findingSignatureQuery = `SELECT EXISTS(SELECT 1 FROM findings WHERE campaign_id = $1 AND signature = $2)`
const recordingByIDQuery = `SELECT id, schema_version, created_at, target_scheme, target_host, target_port, target_path, entry_count, kind, source
		 FROM recordings WHERE id = $1`
const recordingExchangesQuery = `SELECT id, recording_id, request_id, started_at, duration_ms,
				req_method, req_path, req_query, req_headers, req_schema_hints, req_body_b64, req_body_truncated,
				resp_status, resp_headers, resp_body_b64, resp_body_truncated, seq_order, req_force_query
			 FROM exchanges WHERE recording_id = $1 ORDER BY seq_order,id`

// readStatement keeps prepared and plain execution on the same SQL and pool.
// It is immutable once published; database/sql handles concurrent use and rotation.
type readStatement struct {
	db    *sqlx.DB
	query string
	stmt  *sqlx.Stmt
}

func (r readStatement) get(ctx context.Context, dest any, args ...any) error {
	// Legacy constructors still work without a database-owned prepared set.
	if r.stmt == nil {
		return r.db.GetContext(ctx, dest, r.query, args...)
	}
	return r.stmt.GetContext(ctx, dest, args...)
}

func (r readStatement) selectRows(ctx context.Context, dest any, args ...any) error {
	// Preserve the same scanning and cancellation behavior on both paths.
	if r.stmt == nil {
		return r.db.SelectContext(ctx, dest, r.query, args...)
	}
	return r.stmt.SelectContext(ctx, dest, args...)
}

// preparedReads belongs to one Database, with exactly three logical statements.
type preparedReads struct {
	signature readStatement
	recording readStatement
	exchanges readStatement
}

func newPreparedReads(ctx context.Context, database *sqlx.DB) (*preparedReads, error) {
	// Prepare after migrations and publish only a fully initialized set.
	reads := &preparedReads{
		signature: readStatement{db: database, query: findingSignatureQuery},
		recording: readStatement{db: database, query: recordingByIDQuery},
		exchanges: readStatement{db: database, query: recordingExchangesQuery},
	}
	for _, read := range []*readStatement{&reads.signature, &reads.recording, &reads.exchanges} {
		stmt, err := database.PreparexContext(ctx, read.query)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("prepare database read: %w", err), reads.close())
		}
		read.stmt = stmt
	}
	return reads, nil
}

func (r *preparedReads) close() error {
	// Attempt every close even if an earlier statement reports an error.
	var err error
	for _, read := range []readStatement{r.signature, r.recording, r.exchanges} {
		if read.stmt != nil {
			err = errors.Join(err, read.stmt.Close())
		}
	}
	return err
}

// NewFindingStore shares this database's prepared reads with every consumer.
func (d *Database) NewFindingStore(logger zerolog.Logger) *FindingStore {
	store := NewFindingStore(d.DB, logger)
	store.router = d.router
	if d.reads != nil {
		store.signatureRead = d.reads.signature
	}
	return store
}

// NewRecordingStore shares statements without giving stores cleanup ownership.
func (d *Database) NewRecordingStore(logger zerolog.Logger) *RecordingStore {
	store := NewRecordingStore(d.DB, logger)
	if d.reads != nil {
		store.recordingRead = d.reads.recording
		store.exchangesRead = d.reads.exchanges
	}
	return store
}

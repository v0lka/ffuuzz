package db

import (
	"context"
	"database/sql"

	"github.com/lib/pq"

	"ffuuzz/internal/autopilot/contract"
)

var _ contract.ReconMetadataReader = (*RecordingStore)(nil)

// ReadReconMetadata never loads private payload columns. Both statements share
// a repeatable-read snapshot so an appended recording cannot change its counts
// between the metadata and exchange projections.
func (s *RecordingStore) ReadReconMetadata(ctx context.Context, ids []string) (_ contract.ReconMetadata, storageErr error) {
	defer normalizeAutopilotError(&storageErr)
	if len(ids) == 0 || len(ids) > contract.MaxReconRecordings {
		return contract.ReconMetadata{}, contract.ErrInvalid
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !autopilotID(id) || seen[id] {
			return contract.ReconMetadata{}, contract.ErrInvalid
		}
		seen[id] = true
	}
	tx, err := s.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return contract.ReconMetadata{}, err
	}
	defer tx.Rollback() //nolint:errcheck // rollback after commit is harmless
	var rows []reconRecordingRow
	if err := tx.SelectContext(ctx, &rows, reconRecordingsQuery, pq.Array(ids)); err != nil {
		return contract.ReconMetadata{}, err
	}
	if len(rows) != len(ids) {
		return contract.ReconMetadata{}, contract.ErrNotFound
	}
	result := contract.ReconMetadata{Recordings: make([]contract.ReconRecording, 0, len(rows)), Exchanges: []contract.ReconExchange{}}
	for _, row := range rows {
		result.Recordings = append(result.Recordings, contract.ReconRecording{ID: row.ID, Kind: row.Kind, Scheme: row.Scheme, Host: row.Host, Port: row.Port, EntryCount: row.EntryCount, Oversized: row.Oversized})
	}
	var exchanges []reconExchangeRow
	if err := tx.SelectContext(ctx, &exchanges, reconExchangesQuery, pq.Array(ids), contract.MaxReconExchanges+1); err != nil {
		return contract.ReconMetadata{}, err
	}
	if len(exchanges) > contract.MaxReconExchanges {
		result.Truncated = true
		exchanges = exchanges[:contract.MaxReconExchanges]
	}
	for _, row := range exchanges {
		result.Exchanges = append(result.Exchanges, contract.ReconExchange{ID: row.ID, RecordingID: row.RecordingID, Sequence: row.Sequence, Method: row.Method, Path: row.Path, Status: row.Status, Oversized: row.Oversized})
	}
	if err := tx.Commit(); err != nil {
		return contract.ReconMetadata{}, err
	}
	return result, nil
}

const reconRecordingsQuery = `SELECT id, kind,
 CASE WHEN octet_length(target_scheme)<=8 THEN target_scheme ELSE '' END AS scheme,
 CASE WHEN octet_length(target_host)<=2048 THEN target_host ELSE '' END AS host,
 target_port AS port, entry_count,
 (octet_length(target_scheme)>8 OR octet_length(target_host)>2048) AS oversized
 FROM recordings WHERE id=ANY($1::uuid[]) ORDER BY id`

const reconExchangesQuery = `SELECT id, recording_id, seq_order AS sequence,
 CASE WHEN octet_length(req_method)<=32 THEN req_method ELSE '' END AS method,
 CASE WHEN octet_length(req_path)<=8192 THEN req_path ELSE '' END AS path,
 resp_status AS status,
 (octet_length(req_method)>32 OR octet_length(req_path)>8192) AS oversized
 FROM exchanges WHERE recording_id=ANY($1::uuid[])
 ORDER BY recording_id,seq_order,id LIMIT $2`

type reconRecordingRow struct {
	ID         string `db:"id"`
	Kind       string `db:"kind"`
	Scheme     string `db:"scheme"`
	Host       string `db:"host"`
	Port       int    `db:"port"`
	EntryCount int    `db:"entry_count"`
	Oversized  bool   `db:"oversized"`
}

type reconExchangeRow struct {
	ID          string `db:"id"`
	RecordingID string `db:"recording_id"`
	Sequence    int    `db:"sequence"`
	Method      string `db:"method"`
	Path        string `db:"path"`
	Status      int    `db:"status"`
	Oversized   bool   `db:"oversized"`
}

package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/lib/pq"

	"ffuuzz/internal/model"
)

// List returns recording sessions (without entries) with pagination and optional host/path filters.
func (s *RecordingStore) List(ctx context.Context, limit, offset int, filter model.RecordingFilter) (_ []model.RecordingSession, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if limit <= 0 {
		limit = 50
	}

	query := `SELECT id, schema_version, created_at, target_scheme, target_host, target_port, target_path, entry_count, kind, source FROM recordings`
	var conditions []string
	var args []any
	argIdx := 1

	hostFilter, pathPrefix := filter.Host, filter.PathPrefix
	if hostFilter != "" {
		conditions = append(conditions, fmt.Sprintf("target_host = $%d", argIdx))
		args = append(args, hostFilter)
		argIdx++
	}
	if pathPrefix != "" {
		conditions = append(conditions, fmt.Sprintf("target_path LIKE $%d ESCAPE '\\'", argIdx))
		args = append(args, escapeLikePrefix(pathPrefix)+"%")
		argIdx++
	}

	if filter.Scheme != "" {
		conditions = append(conditions, fmt.Sprintf("target_scheme = $%d", argIdx))
		args = append(args, filter.Scheme)
		argIdx++
	}
	if filter.Port != 0 {
		conditions = append(conditions, fmt.Sprintf("target_port = $%d", argIdx))
		args = append(args, filter.Port)
		argIdx++
	}

	if len(conditions) > 0 {
		query += " WHERE " + conditions[0]
		for _, c := range conditions[1:] {
			query += " AND " + c
		}
	}

	// The unique tie-breaker keeps equal timestamps stable across adjacent pages.
	query += fmt.Sprintf(" ORDER BY created_at DESC, id DESC LIMIT $%d OFFSET $%d", argIdx, argIdx+1)
	args = append(args, limit, offset)

	var rows []recordingRow
	if err := s.db.SelectContext(ctx, &rows, query, args...); err != nil {
		return nil, fmt.Errorf("list recordings: %w", err)
	}

	result := make([]model.RecordingSession, len(rows))
	for i, r := range rows {
		result[i] = r.toModel()
	}
	return result, nil
}

// GetByID returns a single recording session. If includeEntries is true, the entries are loaded.
func (s *RecordingStore) GetByID(ctx context.Context, id string, includeEntries bool, maxBodyBytes int) (_ *model.RecordingSession, storageErr error) {
	defer
	// Both execution paths retain the same missing-row and decoding behavior.
	normalizeStorageError(&storageErr)

	var row recordingRow
	err := s.recordingRead.get(ctx, &row, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("get recording: %w", err)
	}

	sess := row.toModel()

	// Load optional entries, then apply body limits and decode schema hints.
	if includeEntries {
		var exRows []exchangeRow
		err = s.exchangesRead.selectRows(ctx, &exRows, id)
		if err != nil {
			return nil, fmt.Errorf("get exchanges: %w", err)
		}
		sess.Entries = make([]model.Exchange, len(exRows))
		for i, er := range exRows {
			sess.Entries[i] = er.toModel(maxBodyBytes, s.logger)
		}
	}

	return &sess, nil
}

// GetByIDs returns multiple recording sessions by their IDs.
// This is more efficient than calling GetByID in a loop.
func (s *RecordingStore) GetByIDs(ctx context.Context, ids []string) (_ []model.RecordingSession, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if len(ids) == 0 {
		return []model.RecordingSession{}, nil
	}

	// A UUID array uses one bind parameter even for large filter-built campaigns.
	const query = `SELECT id, schema_version, created_at, target_scheme, target_host, target_port, target_path, entry_count, kind, source
		 FROM recordings WHERE id = ANY($1::uuid[])`
	var rows []recordingRow
	if err := s.db.SelectContext(ctx, &rows, query, pq.Array(ids)); err != nil {
		return nil, fmt.Errorf("get recordings by ids: %w", err)
	}

	sessions := make([]model.RecordingSession, len(rows))
	for i, row := range rows {
		sessions[i] = row.toModel()
	}

	return sessions, nil
}

// GetTree returns aggregated recording counts grouped by endpoint for building the tree view.
func (s *RecordingStore) GetTree(ctx context.Context) (_ []model.TreeEntry, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var entries []model.TreeEntry
	err := s.db.SelectContext(ctx, &entries,
		`SELECT target_scheme, target_host, target_port, target_path, COUNT(*) as cnt
		 FROM recordings
		 GROUP BY target_scheme, target_host, target_port, target_path
		 ORDER BY target_scheme, target_host, target_port, target_path LIMIT 1001`)
	if err != nil {
		return nil, fmt.Errorf("get tree: %w", err)
	}
	return entries, nil
}

// GetTreePage bounds retrieval for model-facing clients, including large corpora.
func (s *RecordingStore) GetTreePage(ctx context.Context, limit, offset int) (_ []model.TreeEntry, storageErr error) {
	defer normalizeStorageError(&storageErr)
	var entries []model.TreeEntry
	err := s.db.SelectContext(ctx, &entries, `SELECT target_scheme,target_host,target_port,target_path,COUNT(*) as cnt FROM recordings GROUP BY target_scheme,target_host,target_port,target_path ORDER BY target_scheme,target_host,target_port,target_path LIMIT $1 OFFSET $2`, limit, offset)
	return entries, err
}

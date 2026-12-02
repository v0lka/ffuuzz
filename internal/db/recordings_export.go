package db

import (
	"context"
	"database/sql"
	"fmt"

	"ffuuzz/internal/model"
)

// WalkExport streams one exchange at a time from one consistent SELECT snapshot.
// An empty recording is visited once with a nil exchange. Callback errors and
// cancellation stop reading immediately and close the cursor.
func (s *RecordingStore) WalkExport(ctx context.Context, filter model.RecordingFilter, visit func(model.RecordingSession, *model.Exchange) error) (storageErr error) {
	defer normalizeStorageError(&storageErr)
	hostFilter, pathPrefix := filter.Host, filter.PathPrefix
	pattern := ""
	if pathPrefix != "" {
		pattern = escapeLikePrefix(pathPrefix) + "%"
	}
	rows, err := s.db.QueryxContext(ctx, recordingExportQuery, hostFilter, pattern, filter.Scheme, filter.Port)
	if err != nil {
		return fmt.Errorf("export recordings: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var r recordingRow
		var ex exchangeRow
		var exchangeID sql.NullString
		if err := rows.Scan(&r.ID, &r.SchemaVersion, &r.CreatedAt, &r.TargetScheme, &r.TargetHost, &r.TargetPort, &r.TargetPath, &r.EntryCount, &r.Kind, &r.Source,
			&exchangeID, &ex.RequestID, &ex.StartedAt, &ex.DurationMs, &ex.ReqMethod, &ex.ReqPath, &ex.ReqQuery,
			&ex.ReqHeaders, &ex.ReqSchemaHints, &ex.ReqBodyB64, &ex.ReqBodyTrunc,
			&ex.RespStatus, &ex.RespHeaders, &ex.RespBodyB64, &ex.RespBodyTrunc, &ex.ReqForceQuery); err != nil {
			return fmt.Errorf("scan export: %w", err)
		}
		var exchange *model.Exchange
		if exchangeID.Valid {
			ex.ID = exchangeID.String
			value := ex.toModel(0, s.logger)
			exchange = &value
		}
		if err := visit(r.toModel(), exchange); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read export: %w", err)
	}
	return ctx.Err()
}

const recordingExportQuery = `SELECT r.id, r.schema_version, r.created_at,
	r.target_scheme, r.target_host, r.target_port, r.target_path, r.entry_count, r.kind, r.source,
	e.id, COALESCE(e.request_id,''), COALESCE(e.started_at,r.created_at),
	COALESCE(e.duration_ms,0), COALESCE(e.req_method,''), COALESCE(e.req_path,''), COALESCE(e.req_query,''),
	e.req_headers, e.req_schema_hints, COALESCE(e.req_body_b64,''), COALESCE(e.req_body_truncated,false),
	COALESCE(e.resp_status,0), e.resp_headers, COALESCE(e.resp_body_b64,''), COALESCE(e.resp_body_truncated,false), COALESCE(e.req_force_query,false)
	FROM recordings r LEFT JOIN exchanges e ON e.recording_id=r.id
	WHERE ($1='' OR r.target_host=$1) AND ($2='' OR r.target_path LIKE $2 ESCAPE '\')
	AND ($3='' OR r.target_scheme=$3) AND ($4=0 OR r.target_port=$4)
	ORDER BY r.created_at DESC,r.id,e.seq_order,e.id`

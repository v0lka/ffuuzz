package db

import (
	"database/sql"
	"encoding/json"

	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"

	"ffuuzz/internal/model"
)

// RecordingStore provides PostgreSQL-backed persistence for recording sessions
// and their HTTP exchanges.
type RecordingStore struct {
	db     *sqlx.DB
	logger zerolog.Logger

	// Immutable reads may share the Database's fixed prepared statement set.
	recordingRead readStatement
	exchangesRead readStatement
}

// NewRecordingStore creates a RecordingStore backed by the given database connection.
func NewRecordingStore(db *sqlx.DB, logger zerolog.Logger) *RecordingStore {
	return &RecordingStore{
		db: db, logger: logger,
		recordingRead: readStatement{db: db, query: recordingByIDQuery},
		exchangesRead: readStatement{db: db, query: recordingExchangesQuery},
	}
}

// recordingRow is the flat DB row for the recordings table.
type recordingRow struct {
	ID            string              `db:"id"`
	Kind          model.RecordingKind `db:"kind"`
	Source        string              `db:"source"`
	SchemaVersion int                 `db:"schema_version"`
	CreatedAt     sql.NullTime        `db:"created_at"`
	TargetScheme  string              `db:"target_scheme"`
	TargetHost    string              `db:"target_host"`
	TargetPort    int                 `db:"target_port"`
	TargetPath    string              `db:"target_path"`
	EntryCount    int                 `db:"entry_count"`
}

func (r recordingRow) toModel() model.RecordingSession {
	s := model.RecordingSession{
		ID:            r.ID,
		Kind:          r.Kind,
		Source:        r.Source,
		SchemaVersion: r.SchemaVersion,
		Target: model.TargetInfo{
			Scheme: r.TargetScheme,
			Host:   r.TargetHost,
			Port:   r.TargetPort,
			Path:   r.TargetPath,
		},
		EntryCount: r.EntryCount,
	}
	if r.CreatedAt.Valid {
		s.CreatedAt = r.CreatedAt.Time
	}
	return s
}

type exchangeRow struct {
	ID            string       `db:"id"`
	RecordingID   string       `db:"recording_id"`
	RequestID     string       `db:"request_id"`
	StartedAt     sql.NullTime `db:"started_at"`
	DurationMs    int          `db:"duration_ms"`
	ReqMethod     string       `db:"req_method"`
	ReqPath       string       `db:"req_path"`
	ReqQuery      string       `db:"req_query"`
	ReqForceQuery bool         `db:"req_force_query"`
	ReqHeaders    []byte       `db:"req_headers"`

	ReqSchemaHints []byte `db:"req_schema_hints"`
	ReqBodyB64     string `db:"req_body_b64"`
	ReqBodyTrunc   bool   `db:"req_body_truncated"`
	RespStatus     int    `db:"resp_status"`
	RespHeaders    []byte `db:"resp_headers"`
	RespBodyB64    string `db:"resp_body_b64"`
	RespBodyTrunc  bool   `db:"resp_body_truncated"`
	SeqOrder       int    `db:"seq_order"`
}

func (e exchangeRow) toModel(maxBodyBytes int, logger zerolog.Logger) model.Exchange {
	ex := model.Exchange{
		RequestID:  e.RequestID,
		DurationMs: int64(e.DurationMs),
		Request: model.RequestData{
			Method:        e.ReqMethod,
			Path:          e.ReqPath,
			Query:         e.ReqQuery,
			ForceQuery:    e.ReqForceQuery,
			BodyB64:       e.ReqBodyB64,
			BodyTruncated: e.ReqBodyTrunc,
		},
		Response: model.ResponseData{
			Status:        e.RespStatus,
			BodyB64:       e.RespBodyB64,
			BodyTruncated: e.RespBodyTrunc,
		},
	}
	if e.StartedAt.Valid {
		ex.StartedAt = e.StartedAt.Time
	}

	if maxBodyBytes > 0 {
		// The public limit counts decoded bytes, including limits smaller than four.
		var requestCut, responseCut bool
		ex.Request.BodyB64, requestCut = truncateBody(ex.Request.BodyB64, maxBodyBytes)
		ex.Response.BodyB64, responseCut = truncateBody(ex.Response.BodyB64, maxBodyBytes)
		ex.Request.BodyTruncated = ex.Request.BodyTruncated || requestCut
		ex.Response.BodyTruncated = ex.Response.BodyTruncated || responseCut
	}

	if len(e.ReqHeaders) > 0 {
		if err := json.Unmarshal(e.ReqHeaders, &ex.Request.Headers); err != nil {
			logger.Warn().Err(err).Str("exchange_id", e.ID).Msg("unmarshal request headers failed")
		}
	}
	if len(e.ReqSchemaHints) > 0 {
		if err := json.Unmarshal(e.ReqSchemaHints, &ex.Request.SchemaHints); err != nil {
			logger.Warn().Err(err).Str("exchange_id", e.ID).Msg("unmarshal request schema hints failed")
		}
	}
	if len(e.RespHeaders) > 0 {
		if err := json.Unmarshal(e.RespHeaders, &ex.Response.Headers); err != nil {
			logger.Warn().Err(err).Str("exchange_id", e.ID).Msg("unmarshal response headers failed")
		}
	}
	return ex
}

// ErrRecordingsInUse preserves the public alias for referenced-recording conflicts.
var ErrRecordingsInUse = model.ErrRecordingsInUse

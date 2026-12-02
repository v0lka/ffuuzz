// Package recorder captures HTTP exchanges to JSONL files for later replay.
package recorder

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/httputil"
	"ffuuzz/internal/logging"
	"ffuuzz/internal/model"
)

// TxRecord is the JSONL representation of a single recorded HTTP transaction.
type TxRecord struct {
	RequestID   string              `json:"request_id"`
	Time        time.Time           `json:"time"`
	Method      string              `json:"method"`
	URL         string              `json:"url"`
	ReqHeaders  map[string][]string `json:"req_headers,omitempty"`
	ReqBody     string              `json:"req_body,omitempty"`
	ReqTrunc    bool                `json:"req_truncated"`
	RespStatus  int                 `json:"resp_status"`
	RespHeaders map[string][]string `json:"resp_headers,omitempty"`
	RespBody    string              `json:"resp_body,omitempty"`
	RespTrunc   bool                `json:"resp_truncated"`
	Timings     map[string]int64    `json:"timings_ms,omitempty"`
}

type Recorder interface {
	Record(tx *TxRecord) error
	Close() error
}

type jsonl struct {
	capture *captureTracker
	f       *os.File
	mu      sync.Mutex
	limit   int64
}

func NewJSONL(path string, limits ...int64) (Recorder, error) {
	limit := int64(128 << 20)
	if len(limits) > 0 && limits[0] > 0 {
		limit = limits[0]
	}
	// Keep recorded traffic readable only by its owner.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &jsonl{f: f, limit: limit, capture: newCaptureTracker("jsonl")}, nil
}

func (j *jsonl) Record(tx *TxRecord) (err error) {
	j.capture.begin()
	var reason model.CaptureFailureReason
	defer func() { j.capture.finish(err, reason) }()
	if tx == nil {
		reason = model.CaptureInvalidRecord
		return errors.New("record is required")
	}

	j.mu.Lock()
	defer j.mu.Unlock()

	b, err := json.Marshal(tx)
	if err != nil {
		reason = model.CaptureInvalidRecord
		return err
	}
	b = append(b, '\n')

	if j.f == nil {
		return os.ErrClosed
	}
	if j.limit > 0 {
		info, err := j.f.Stat()
		if err != nil {
			return err
		}
		if int64(len(b)) > j.limit-info.Size() {
			return model.ErrStorageLimit
		}
	}
	if _, err := j.f.Write(b); err != nil {
		return err
	}
	return nil
}

func (j *jsonl) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.f == nil {
		return nil
	}
	err := j.f.Close()
	j.f = nil
	return err
}

// EncodeBodyToBase64 encodes a byte slice as a standard base64 string.
func EncodeBodyToBase64(b []byte) string {
	return base64.StdEncoding.EncodeToString(b)
}

// TxRecordToExchange converts a TxRecord to a model.Exchange.
func TxRecordToExchange(tx TxRecord) model.Exchange {
	u, _ := url.Parse(tx.URL) //nolint:errcheck // nil u is handled below
	path := ""
	query := ""
	forceQuery := false
	if u != nil {
		// Preserve escaped delimiters; the decoded path belongs only in the catalogue.
		path = u.EscapedPath()
		if path == "" {
			path = "/"
		}
		query = u.RawQuery
		forceQuery = u.ForceQuery
	}

	durationMs := int64(0)
	if ms, ok := tx.Timings["total_ms"]; ok {
		durationMs = ms
	}

	return model.Exchange{
		RequestID:  tx.RequestID,
		StartedAt:  tx.Time,
		DurationMs: durationMs,
		Request: model.RequestData{
			Method:        tx.Method,
			Path:          path,
			Query:         query,
			ForceQuery:    forceQuery,
			Headers:       tx.ReqHeaders,
			BodyB64:       tx.ReqBody,
			BodyTruncated: tx.ReqTrunc,
		},
		Response: model.ResponseData{
			Status:        tx.RespStatus,
			Headers:       tx.RespHeaders,
			BodyB64:       tx.RespBody,
			BodyTruncated: tx.RespTrunc,
		},
	}
}

// ExchangeToTxRecord converts a model.Exchange back to a TxRecord.
func ExchangeToTxRecord(ex model.Exchange, baseURL string) TxRecord {
	fullURL := httputil.RequestURL(baseURL, ex.Request.Path, ex.Request.Query, ex.Request.ForceQuery)
	return TxRecord{
		RequestID:   ex.RequestID,
		Time:        ex.StartedAt,
		Method:      ex.Request.Method,
		URL:         fullURL,
		ReqHeaders:  ex.Request.Headers,
		ReqBody:     ex.Request.BodyB64,
		ReqTrunc:    ex.Request.BodyTruncated,
		RespStatus:  ex.Response.Status,
		RespHeaders: ex.Response.Headers,
		RespBody:    ex.Response.BodyB64,
		RespTrunc:   ex.Response.BodyTruncated,
		Timings:     map[string]int64{"total_ms": ex.DurationMs},
	}
}

// RecordingInserter atomically finds or appends sessions across concurrent callers.
type RecordingInserter interface {
	FindOrAppend(ctx context.Context, sess model.RecordingSession) (string, bool, error)
}

// DBRecorder implements Recorder by grouping transactions by endpoint
// (scheme+host+port+path) and appending exchanges to existing recordings.
// When a Resolver is provided, paths are normalised before storage and
// the resolver tracks cardinality for statistical collapse detection.
type DBRecorder struct {
	capture  *captureTracker
	store    RecordingInserter
	resolver *endpoint.Resolver
	logger   zerolog.Logger
	slots    chan struct{}
}

// NewDBRecorder creates a recorder that writes directly to the database.
// Transactions to the same endpoint are grouped into a single RecordingSession.
// If resolver is non-nil, paths are heuristically normalised and fed to the
// resolver for statistical collapse detection.
func NewDBRecorder(store RecordingInserter, resolver *endpoint.Resolver, logger zerolog.Logger) *DBRecorder {
	return &DBRecorder{
		store:    store,
		resolver: resolver,
		logger:   logger,
		slots:    make(chan struct{}, 8),
		capture:  newCaptureTracker("database"),
	}
}

func (d *DBRecorder) Record(tx *TxRecord) error {
	return d.record(context.Background(), tx)
}

// CaptureStatus exposes counts without HTTP payloads, URLs or storage errors.
func (d *DBRecorder) CaptureStatus() model.CaptureStatus { return d.capture.snapshot() }
func (j *jsonl) CaptureStatus() model.CaptureStatus      { return j.capture.snapshot() }

func (d *DBRecorder) record(parent context.Context, tx *TxRecord) (err error) {
	d.capture.begin()
	var reason model.CaptureFailureReason
	defer func() { d.capture.finish(err, reason) }()
	if tx == nil {
		reason = model.CaptureInvalidRecord
		return errors.New("record is required")
	}

	// Include admission and database pool waits in the same bounded operation.
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	select {
	case d.slots <- struct{}{}:
		defer func() { <-d.slots }()
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reason = model.CaptureAdmissionTimeout
		}
		return ctx.Err()
	}

	// Parse URL to extract target info
	u, err := url.Parse(tx.URL)
	if err != nil {
		reason = model.CaptureInvalidRecord
		d.logger.Warn().Err(logging.ErrorForLog(err)).Str("url", logging.URLForLog(tx.URL)).Msg("failed to parse URL for recording")
		return err
	}

	// Extract scheme, host, port, path
	scheme := u.Scheme
	if scheme == "" {
		scheme = "http"
	}
	host := u.Hostname()
	if host == "" {
		host = "unknown"
	}
	port := 80
	if u.Port() != "" {
		port, err = strconv.Atoi(u.Port())
		if err != nil {
			d.logger.Warn().Err(logging.ErrorForLog(err)).Str("url", logging.URLForLog(tx.URL)).Str("port", u.Port()).Msg("failed to parse port from URL, using default")
			port = 80
		}
	} else if scheme == "https" {
		port = 443
	}
	path := u.Path

	// Phase 1: heuristic normalisation (regex-based, immediate).
	path = endpoint.NormalizePath(path)

	origin := endpoint.Origin{Scheme: scheme, Host: host, Port: port}

	// Create session — ID is not set because FindOrAppend manages IDs
	sess := model.RecordingSession{
		SchemaVersion: 1,
		Kind:          model.RecordingIndependent,
		Source:        "proxy",
		CreatedAt:     tx.Time,
		Target: model.TargetInfo{
			Scheme: scheme,
			Host:   host,
			Port:   port,
			Path:   path,
		},
		Entries:    []model.Exchange{TxRecordToExchange(*tx)},
		EntryCount: 1,
	}

	persist := func(path string) error {
		sess.Target.Path = path
		_, _, writeErr := d.store.FindOrAppend(ctx, sess)
		return writeErr
	}
	if d.resolver != nil {
		err = d.resolver.RecordPath(ctx, origin, path, persist)
	} else {
		err = persist(path)
	}
	if err != nil {
		d.logger.Error().Err(err).Str("request_id", tx.RequestID).Msg("failed to record exchange to database")
		return err
	}
	return nil
}

func (d *DBRecorder) Close() error {
	return nil // No resources to close
}

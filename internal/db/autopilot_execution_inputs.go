package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/lib/pq"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
)

var _ contract.ReconExecutionReader = (*RecordingStore)(nil)

// This bound is checked by SQL before any private payload reaches Go. The
// serialized bundle has a second exact byte bound before publication.
const executionInputSizeQuery = `SELECT
 (SELECT COALESCE(sum(ffuuzz_payload_size(to_jsonb(r))),0) FROM recordings r WHERE id=ANY($1::uuid[]))+
 COALESCE(sum(ffuuzz_payload_size(to_jsonb(e))),0),count(*)
 FROM exchanges e WHERE recording_id=ANY($1::uuid[])`

const executionInputRecordingsQuery = `SELECT id,schema_version,created_at,target_scheme,target_host,target_port,target_path,entry_count,kind,source
 FROM recordings WHERE id=ANY($1::uuid[]) ORDER BY id`

const executionInputExchangesQuery = `SELECT id,recording_id,request_id,started_at,duration_ms,req_method,req_path,req_query,req_headers,req_schema_hints,
 req_body_b64,req_body_truncated,resp_status,resp_headers,resp_body_b64,resp_body_truncated,seq_order,req_force_query
 FROM exchanges WHERE recording_id=ANY($1::uuid[]) ORDER BY recording_id,seq_order,id LIMIT $2`

// ReadReconExecution captures the original ordered sessions and inventory facts
// in one MVCC snapshot. Any missing/oversized/ambiguous source rejects the whole
// import; a metadata-only approximation cannot authorize later execution.
func (s *RecordingStore) ReadReconExecution(ctx context.Context, ids []string) (_ contract.ReconMetadata, _ []contract.ExecutionRecording, storageErr error) {
	defer normalizeAutopilotError(&storageErr)
	if len(ids) == 0 || len(ids) > contract.MaxReconRecordings {
		return contract.ReconMetadata{}, nil, contract.ErrInvalid
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if !autopilotID(id) || seen[id] {
			return contract.ReconMetadata{}, nil, contract.ErrInvalid
		}
		seen[id] = true
	}
	tx, err := s.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return contract.ReconMetadata{}, nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var size, count int64
	if err := tx.QueryRowxContext(ctx, executionInputSizeQuery, pq.Array(ids)).Scan(&size, &count); err != nil {
		return contract.ReconMetadata{}, nil, err
	}
	if size > contract.MaxSnapshotBytes || count > contract.MaxReconExchanges {
		return contract.ReconMetadata{}, nil, fmt.Errorf("%w: %w", contract.ErrExecutionInputsUnavailable, contract.ErrLimit)
	}
	var recordings []recordingRow
	if err := tx.SelectContext(ctx, &recordings, executionInputRecordingsQuery, pq.Array(ids)); err != nil {
		return contract.ReconMetadata{}, nil, err
	}
	if len(recordings) != len(ids) {
		return contract.ReconMetadata{}, nil, contract.ErrNotFound
	}
	metadata := contract.ReconMetadata{Recordings: []contract.ReconRecording{}, Exchanges: []contract.ReconExchange{}}
	sessions, indices := make([]model.RecordingSession, len(recordings)), map[string]int{}
	result := make([]contract.ExecutionRecording, len(recordings))
	for i, row := range recordings {
		if !autopilotID(row.ID) || indices[row.ID] != 0 {
			return contract.ReconMetadata{}, nil, contract.ErrInvalid
		}
		if row.Kind != model.RecordingIndependent && row.Kind != model.RecordingScenario || row.EntryCount < 1 || row.EntryCount > contract.MaxReconExchanges || len(row.TargetHost) > 2048 || row.TargetPort < 1 || row.TargetPort > 65535 || row.TargetScheme != "http" && row.TargetScheme != "https" {
			return contract.ReconMetadata{}, nil, contract.ErrExecutionInputsUnavailable
		}
		indices[row.ID] = i + 1
		sessions[i] = row.toModel()
		sessions[i].Entries = []model.Exchange{}
		result[i] = contract.ExecutionRecording{ID: row.ID, Kind: string(row.Kind), ExchangeIDs: []string{}, ExchangeSequences: []int{}, ExchangeSHA256: []string{}}
		metadata.Recordings = append(metadata.Recordings, contract.ReconRecording{ID: row.ID, Kind: string(row.Kind), Scheme: row.TargetScheme, Host: row.TargetHost, Port: row.TargetPort, EntryCount: row.EntryCount})
	}
	var exchanges []exchangeRow
	if err := tx.SelectContext(ctx, &exchanges, executionInputExchangesQuery, pq.Array(ids), contract.MaxReconExchanges+1); err != nil {
		return contract.ReconMetadata{}, nil, err
	}
	if len(exchanges) != int(count) || len(exchanges) > contract.MaxReconExchanges {
		return contract.ReconMetadata{}, nil, contract.ErrConflict
	}
	seenExchanges := map[string]bool{}
	for _, row := range exchanges {
		index := indices[row.RecordingID] - 1
		if index < 0 || !autopilotID(row.ID) || seenExchanges[row.ID] || row.SeqOrder < 0 {
			return contract.ReconMetadata{}, nil, contract.ErrInvalid
		}
		if row.ReqBodyTrunc || len(row.ReqMethod) > 32 || row.ReqMethod == "" || len(row.ReqPath) > 8192 || !strings.HasPrefix(row.ReqPath, "/") || strings.Count(row.ReqPath, "/") > 64 {
			return contract.ReconMetadata{}, nil, contract.ErrExecutionInputsUnavailable
		}
		for _, c := range row.ReqMethod {
			if c < 'A' || c > 'Z' {
				return contract.ReconMetadata{}, nil, contract.ErrExecutionInputsUnavailable
			}
		}
		stored := &result[index]
		if n := len(stored.ExchangeSequences); n > 0 && stored.ExchangeSequences[n-1] >= row.SeqOrder {
			return contract.ReconMetadata{}, nil, contract.ErrInvalid
		}
		exchange, err := strictExecutionExchange(row)
		if err != nil {
			return contract.ReconMetadata{}, nil, err
		}
		payload, err := json.Marshal(exchange)
		if err != nil {
			return contract.ReconMetadata{}, nil, contract.ErrInvalid
		}
		digest := sha256.Sum256(payload)
		stored.ExchangeIDs = append(stored.ExchangeIDs, row.ID)
		stored.ExchangeSequences = append(stored.ExchangeSequences, row.SeqOrder)
		stored.ExchangeSHA256 = append(stored.ExchangeSHA256, hex.EncodeToString(digest[:]))
		sessions[index].Entries = append(sessions[index].Entries, exchange)
		seenExchanges[row.ID] = true
		metadata.Exchanges = append(metadata.Exchanges, contract.ReconExchange{ID: row.ID, RecordingID: row.RecordingID, Sequence: row.SeqOrder, Method: row.ReqMethod, Path: row.ReqPath, Status: row.RespStatus})
	}
	bytes := 0
	for i, session := range sessions {
		if len(session.Entries) != session.EntryCount {
			return contract.ReconMetadata{}, nil, contract.ErrExecutionInputsUnavailable
		}
		payload, err := json.Marshal(session)
		if err != nil {
			return contract.ReconMetadata{}, nil, contract.ErrInvalid
		}
		bytes += len(payload)
		if bytes > contract.MaxSnapshotBytes {
			return contract.ReconMetadata{}, nil, fmt.Errorf("%w: %w", contract.ErrExecutionInputsUnavailable, contract.ErrLimit)
		}
		result[i].Session = payload
	}
	if err := tx.Commit(); err != nil {
		return contract.ReconMetadata{}, nil, err
	}
	return metadata, result, nil
}

// Ordinary preview decoding tolerates corrupt metadata. An execution snapshot
// must reject it rather than silently replaying a request without its headers.
func strictExecutionExchange(row exchangeRow) (model.Exchange, error) {
	exchange := model.Exchange{RequestID: row.RequestID, DurationMs: int64(row.DurationMs), Request: model.RequestData{Method: row.ReqMethod, Path: row.ReqPath, Query: row.ReqQuery, ForceQuery: row.ReqForceQuery, BodyB64: row.ReqBodyB64, BodyTruncated: row.ReqBodyTrunc}, Response: model.ResponseData{Status: row.RespStatus, BodyB64: row.RespBodyB64, BodyTruncated: row.RespBodyTrunc}}
	if row.StartedAt.Valid {
		exchange.StartedAt = row.StartedAt.Time
	}
	for _, field := range []struct {
		raw    []byte
		target any
	}{{row.ReqHeaders, &exchange.Request.Headers}, {row.RespHeaders, &exchange.Response.Headers}, {row.ReqSchemaHints, &exchange.Request.SchemaHints}} {
		if len(field.raw) != 0 {
			decoder := json.NewDecoder(bytes.NewReader(field.raw))
			decoder.DisallowUnknownFields()
			if decoder.Decode(field.target) != nil || decoder.Decode(new(any)) != io.EOF {
				return model.Exchange{}, contract.ErrInvalid
			}
		}
	}
	for _, body := range []string{row.ReqBodyB64, row.RespBodyB64} {
		if _, err := base64.StdEncoding.Strict().DecodeString(body); err != nil {
			return model.Exchange{}, contract.ErrInvalid
		}
	}
	return exchange, nil
}

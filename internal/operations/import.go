package operations

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/harconv"
	"ffuuzz/internal/model"
	"ffuuzz/internal/openapi"
	"golang.org/x/net/http/httpguts"
)

type ImportInput struct {
	Format          string   `json:"format"`
	Data            string   `json:"data"`
	BaseURL         string   `json:"base_url,omitempty"`
	ExcludePatterns []string `json:"exclude_patterns,omitempty"`
}
type ImportResult struct {
	Imported          int      `json:"imported"`
	Skipped           int      `json:"skipped"`
	Failed            int      `json:"failed"`
	Total             int      `json:"total"`
	SessionIDs        []string `json:"session_ids"`
	SkippedSessionIDs []string `json:"skipped_session_ids"`
	Errors            []string `json:"errors,omitempty"`
	Filtered          int      `json:"filtered,omitempty"`
	SourceEntries     int      `json:"source_entries,omitempty"`
	SourceVersion     string   `json:"source_version,omitempty"`
}

func PrepareImportContext(ctx context.Context, in ImportInput) ([]model.RecordingSession, ImportResult, error) {
	out := ImportResult{}
	if err := ctx.Err(); err != nil {
		return nil, out, err
	}
	if len(in.Data) == 0 || len(in.Data) > MaxImportBytes {
		return nil, out, Fail("BODY_TOO_LARGE", "import must contain 1 byte to 10 MiB", KindTooLarge)
	}
	if len(in.ExcludePatterns) > 64 {
		return nil, out, Fail("INVALID_OPTIONS", "at most 64 exclude patterns allowed", KindInvalid)
	}
	for _, p := range in.ExcludePatterns {
		if len(p) > 2048 {
			return nil, out, Fail("INVALID_OPTIONS", "exclude pattern exceeds 2048 bytes", KindInvalid)
		}
	}
	var sessions []model.RecordingSession
	switch in.Format {
	case "json":
		var req struct {
			Sessions []model.RecordingSession `json:"sessions"`
		}
		if err := json.Unmarshal([]byte(in.Data), &req); err != nil {
			return nil, out, Fail("INVALID_BODY", "invalid recordings JSON", KindInvalid)
		}
		sessions = req.Sessions
	case "har":
		rows, stats, err := harconv.ParseContext(ctx, []byte(in.Data), harconv.Options{ExcludePatterns: in.ExcludePatterns})
		if ctx.Err() != nil {
			return nil, out, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, out, Fail("IMPORT_TIMEOUT", "HAR import exceeded its processing budget", KindRequestTimeout)
		}
		// Only the explicit all-filtered outcome is a successful empty import.
		if err != nil && !errors.Is(err, harconv.ErrAllFiltered) {
			return nil, out, Fail("INVALID_HAR", "invalid or unsupported HAR", KindInvalid)
		}
		sessions = rows
		out.Filtered = stats.Filtered
		out.SourceEntries = stats.Entries
		out.SourceVersion = "1.2"
	case "openapi":
		var err error
		sessions, out.SourceVersion, err = openapi.ImportContext(ctx, []byte(in.Data), openapi.Options{BaseURL: in.BaseURL})
		if err != nil {
			if ctx.Err() != nil {
				return nil, out, ctx.Err()
			}
			if errors.Is(err, context.DeadlineExceeded) {
				return nil, out, Fail("IMPORT_TIMEOUT", "OpenAPI import exceeded its processing budget", KindRequestTimeout)
			}
			return nil, out, Fail("INVALID_OPENAPI", "could not generate OpenAPI seeds", KindInvalid)
		}
		for _, s := range sessions {
			out.SourceEntries += len(s.Entries)
			if s.Target.Host == "" || (s.Target.Scheme != "http" && s.Target.Scheme != "https") || s.Target.Port < 1 || s.Target.Port > 65535 {
				return nil, out, Fail("INVALID_OPENAPI", "generated target is invalid", KindInvalid)
			}
		}
	default:
		return nil, out, Fail("INVALID_FORMAT", "format must be json, har or openapi", KindInvalid)
	}
	if len(sessions) == 0 && in.Format == "json" {
		return nil, out, Fail("EMPTY_SESSIONS", "sessions array is empty", KindInvalid)
	}
	sessions, err := normalizeImportSessions(ctx, sessions)
	if err != nil {
		return nil, out, err
	}
	return sessions, out, nil
}

// Normalize and validate the complete selection before writes, for every entry point.
func normalizeImportSessions(ctx context.Context, sessions []model.RecordingSession) ([]model.RecordingSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(sessions) > 10000 {
		return nil, Fail("IMPORT_LIMIT", "at most 10000 sessions per import", KindTooLarge)
	}
	// Own metadata before normalizing IDs; callers retain their original selection.
	prepared := append([]model.RecordingSession(nil), sessions...)
	seen := make(map[string]bool, len(sessions))
	for i := range prepared {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id, err := NormalizeID(prepared[i].ID)
		if err != nil {
			return nil, Fail("INVALID_RECORDING", fmt.Sprintf("session at index %d: id must be a valid UUID", i), KindInvalid)
		}
		if seen[id] {
			return nil, Fail("DUPLICATE_ID", "duplicate session ID in request", KindConflict)
		}
		prepared[i].ID = id
		seen[id] = true
	}
	// Reject corrupt representations before either transport can accept a job.
	for i, session := range prepared {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if reason := invalidImportedSession(session); reason != "" {
			return nil, Fail("INVALID_RECORDING", fmt.Sprintf("session at index %d: %s", i, reason), KindInvalid)
		}
	}
	return prepared, ctx.Err()
}

// Omitted legacy metadata remains valid; supplied wire data must be decodable.
func invalidImportedSession(session model.RecordingSession) string {
	// JSON without a kind is an explicitly supplied legacy scenario.
	if session.Kind != "" && !session.Kind.Valid() {
		return "kind must be independent, scenario or unclassified"
	}
	switch session.Source {
	case "", "legacy", "proxy", "har", "openapi", "crawl", "json":
	default:
		return "invalid recording source"
	}
	switch {
	case session.Target.Scheme != "" && session.Target.Scheme != "http" && session.Target.Scheme != "https":
		return "scheme must be http or https"
	case session.Target.Port < 0 || session.Target.Port > 65535:
		return "port must be omitted or between 1 and 65535"
	case len(session.Target.Host) > 253:
		return "host exceeds 253 characters"
	case len(session.Target.Path) > 2048:
		return "path exceeds 2048 characters"
	}
	for i, exchange := range session.Entries {
		if method := exchange.Request.Method; method != "" && !httpguts.ValidHeaderFieldName(method) {
			return fmt.Sprintf("entry %d has an invalid HTTP method", i)
		}
		// Decode into a sink to validate large bodies without another full allocation.
		for _, body := range []string{exchange.Request.BodyB64, exchange.Response.BodyB64} {
			if _, err := io.Copy(io.Discard, base64.NewDecoder(base64.StdEncoding, strings.NewReader(body))); err != nil {
				return fmt.Sprintf("entry %d has an invalid base64 body", i)
			}
		}
	}
	return ""
}

func (s *RecordingService) saveSessions(ctx context.Context, sessions []model.RecordingSession) ImportResult {
	out := ImportResult{Total: len(sessions), SessionIDs: []string{}, SkippedSessionIDs: []string{}}
	for i, session := range sessions {
		if err := ctx.Err(); err != nil {
			out.Failed += len(sessions) - i
			out.Errors = append(out.Errors, "import canceled")
			break
		}
		session = model.ImportedRecording(session)
		session.Target.Path = endpoint.NormalizePath(session.Target.Path)
		inserted, err := s.cfg.Recordings.Upsert(ctx, session)
		if err != nil {
			out.Failed++
			if len(out.Errors) < 50 {
				out.Errors = append(out.Errors, fmt.Sprintf("session at index %d: import failed", i))
			}
			continue
		}
		if inserted {
			out.Imported++
			out.SessionIDs = append(out.SessionIDs, session.ID)
		} else {
			out.Skipped++
			out.SkippedSessionIDs = append(out.SkippedSessionIDs, session.ID)
		}
	}
	return out
}
func (s *RecordingService) Import(ctx context.Context, in ImportInput) (ImportResult, error) {
	ctx, finish, err := s.BeginRecordingImport(ctx)
	if err != nil {
		return ImportResult{}, err
	}
	defer finish()
	rows, meta, err := PrepareImportContext(ctx, in)
	if err != nil {
		return meta, err
	}
	return s.ImportPrepared(ctx, rows, meta)
}

// ImportPrepared persists validated in-memory seeds without parsing twice.
// Callers must use PrepareImportContext before accepting a background job.
func (s *RecordingService) ImportPrepared(ctx context.Context, rows []model.RecordingSession, meta ImportResult) (ImportResult, error) {
	rows, err := normalizeImportSessions(ctx, rows)
	if err != nil {
		return meta, err
	}
	if s.cfg.Recordings == nil {
		return meta, Fail("UNAVAILABLE", "recording storage unavailable", KindUnavailable)
	}
	out := s.saveSessions(ctx, rows)
	out.Filtered = meta.Filtered
	out.SourceEntries = meta.SourceEntries
	out.SourceVersion = meta.SourceVersion
	if out.Failed > 0 {
		return out, Fail("PARTIAL_IMPORT", strings.Join(out.Errors, "; "), KindUnprocessable)
	}
	return out, nil
}

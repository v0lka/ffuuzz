package operations

import (
	"context"
	"errors"
	"strconv"

	"github.com/google/uuid"

	"ffuuzz/internal/curlexport"
	"ffuuzz/internal/model"
)

// A nil ExchangeIndex is omitted; a present value is validated after loading the
// source, including an explicitly empty value.
type CURLSelection struct {
	RequestID     string
	ExchangeIndex *string
}

func (s *RecordingService) RecordingCURL(ctx context.Context, id string, selection CURLSelection) (*curlexport.Export, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	sess, err := s.RecordingDetail(ctx, id, false, 0)
	if err != nil {
		return nil, storageError(err, "GET_FAILED")
	}
	target := sess.Target
	if ValidateRecordingScheme(target.Scheme) != nil || target.Host == "" || ValidateRecordingPort(target.Port) != nil {
		return nil, Fail("CURL_UNSUPPORTED", "recording target is invalid", KindUnprocessable)
	}
	// Validate selectors before asking storage for a bounded, complete request.
	index := -1
	if selection.ExchangeIndex != nil {
		if selection.RequestID != "" {
			return nil, Fail("INVALID_SELECTOR", "choose request_id or exchange_index", KindInvalid)
		}
		index, err = strconv.Atoi(*selection.ExchangeIndex)
		if err != nil || index < 0 || index > MaxPageOffset {
			return nil, Fail("INVALID_SELECTOR", "exchange_index must select an existing exchange", KindInvalid)
		}
	}
	if len(selection.RequestID) > 4096 {
		return nil, Fail("INVALID_SELECTOR", "request_id is too large", KindInvalid)
	}
	reader, ok := s.cfg.Recordings.(interface {
		CURLExchanges(context.Context, string, string, int) ([]model.Exchange, error)
	})
	if !ok {
		return nil, Fail("UNAVAILABLE", "bounded request export unavailable", KindUnavailable)
	}
	entries, err := reader.CURLExchanges(ctx, id, selection.RequestID, index)
	if errors.Is(err, model.ErrRecordingReadLimit) {
		return nil, recordingReadLimit()
	}
	if err != nil {
		return nil, storageError(err, "GET_FAILED")
	}
	if len(entries) == 0 {
		if index >= 0 {
			return nil, Fail("INVALID_SELECTOR", "exchange_index must select an existing exchange", KindInvalid)
		}
		if selection.RequestID != "" {
			return nil, Fail("NOT_FOUND", "request not found in session", KindNotFound)
		}
	}
	// SQL already applied the global index; rendering now sees only the selected row.
	if index >= 0 {
		local := "0"
		selection.ExchangeIndex = &local
	}
	copy := *sess
	copy.Entries = entries
	out, err := exportSessionCURL(target.Origin(), copy, nil, selection)
	if err == nil && len(entries) == 1 && sess.EntryCount > 1 {
		out.Limitations = append(out.Limitations, "exports one exchange; preceding login/session steps are not executed")
	}
	return out, err
}

func (s *FindingService) FindingCURL(ctx context.Context, id string, selection CURLSelection) (*curlexport.Export, error) {
	canonical, err := uuid.Parse(id)
	if err != nil {
		return nil, ValidateID(id)
	}
	id = canonical.String()
	artifact, err := s.FindingArtifact(ctx, id)
	if err != nil {
		return nil, storageError(err, "GET_FAILED")
	}
	// Check the row before opening the file, then verify any payload identity.
	if artifact.FindingID != "" && artifact.FindingID != id {
		return nil, Fail("INVALID_ARTIFACT", "artifact identity does not match the finding", KindUnprocessable)
	}
	data, err := ReadPublishedArtifactData(ctx, s.cfg.ArtifactDir, *artifact)
	if err != nil {
		return nil, err
	}
	payload, err := parseArtifactPayload(data)
	if err != nil {
		return nil, err
	}
	if payload.FindingID != "" && payload.FindingID != id {
		return nil, Fail("INVALID_ARTIFACT", "artifact identity does not match the finding", KindUnprocessable)
	}
	return exportSessionCURL(payload.Target.BaseURL, payload.Session, payload.MatchedExchangeIndex, selection)
}

func exportSessionCURL(baseURL string, sess model.RecordingSession, matched *int, selection CURLSelection) (*curlexport.Export, error) {
	index, err := selection.exchangeIndex(sess, matched)
	if err != nil {
		return nil, err
	}
	out, err := curlexport.Render(baseURL, sess.Entries[index])
	if err != nil {
		var unsupported *curlexport.UnsupportedError
		if errors.As(err, &unsupported) {
			return nil, Fail("CURL_UNSUPPORTED", unsupported.Reason, KindUnprocessable)
		}
		return nil, storageError(err, "CURL_FAILED")
	}
	if len(sess.Entries) > 1 {
		out.Limitations = append(out.Limitations, "exports one exchange; preceding login/session steps are not executed")
	}
	return &out, nil
}

func (selection CURLSelection) exchangeIndex(sess model.RecordingSession, matched *int) (int, error) {
	index := -1
	if selection.ExchangeIndex != nil {
		if selection.RequestID != "" {
			return 0, Fail("INVALID_SELECTOR", "choose request_id or exchange_index", KindInvalid)
		}
		n, err := strconv.Atoi(*selection.ExchangeIndex)
		if err != nil || n < 0 || n >= len(sess.Entries) {
			return 0, Fail("INVALID_SELECTOR", "exchange_index must select an existing exchange", KindInvalid)
		}
		index = n
	} else if requestID := selection.RequestID; requestID != "" {
		for i, ex := range sess.Entries {
			if ex.RequestID == requestID {
				if index >= 0 {
					return 0, Fail("AMBIGUOUS_REQUEST", "request_id matches multiple exchanges", KindConflict)
				}
				index = i
			}
		}
		if index < 0 {
			return 0, Fail("NOT_FOUND", "request not found in session", KindNotFound)
		}
	} else if matched != nil {
		index = *matched
	} else if len(sess.Entries) == 1 {
		index = 0
	} else {
		return 0, Fail("REQUEST_REQUIRED", "request_id or exchange_index is required for a session with multiple exchanges", KindInvalid)
	}
	if index < 0 || index >= len(sess.Entries) {
		return 0, Fail("CURL_UNSUPPORTED", "matched exchange is missing from artifact", KindUnprocessable)
	}
	return index, nil
}

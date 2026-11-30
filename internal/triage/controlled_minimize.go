package triage

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/stateful"
	"github.com/rs/zerolog"
)

// ControlledCheck adds the two non-formal criteria to the shared replay inputs.
// Verification delegates to the existing confirmers, including their fresh
// contexts, exact exchange/rule/phase/budget and strict majority requirements.
type ControlledCheck struct {
	FormalCheck
	TimeoutPhase string
	HTTPStatus   int
}

type MinimizeOptions struct {
	MaxChecks int
	TimeLimit time.Duration
}

type ControlledMinimizeResult struct {
	Check ControlledCheck
	Info  *model.MinimizationInfo
}

func cloneControlledSession(s model.RecordingSession) model.RecordingSession {
	s.Entries = append([]model.Exchange(nil), s.Entries...)
	for i := range s.Entries {
		s.Entries[i] = model.CloneExchange(s.Entries[i])
	}
	s.EntryCount = len(s.Entries)
	return s
}

func cloneControlledCheck(c ControlledCheck) ControlledCheck {
	c.Candidate = cloneControlledSession(c.Candidate)
	c.Control = cloneControlledSession(c.Control)
	if c.Sequence != nil {
		p := *c.Sequence
		p.Order = append([]int(nil), p.Order...)
		if p.StateTransition != nil {
			transition := *p.StateTransition
			p.StateTransition = &transition
		}
		c.Sequence = &p
	}
	return c
}

func sessionDigest(s model.RecordingSession) string {
	data, _ := json.Marshal(s)
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func (t *Triager) confirmControlled(ctx context.Context, c ControlledCheck, rep SessionReplayer, logger zerolog.Logger) (bool, *model.MinimizationInfo, error) {
	proof := &model.MinimizationInfo{}
	var ok bool
	var err error
	switch c.Type {
	case model.FindingTimeout:
		ok, proof.TimeoutEvidence, err = t.ConfirmTimeout(ctx, TimeoutCheck{Sequence: c.Sequence, Candidate: c.Candidate, Control: c.Control, ExchangeIndex: c.ExchangeIndex, Phase: c.TimeoutPhase, BaseURL: c.BaseURL, Runs: c.Runs, Timeout: c.Timeout, ExtractionRules: c.ExtractionRules}, rep, logger)
	case model.FindingServerError:
		ok, proof.ServerErrorEvidence, err = t.ConfirmServerError(ctx, ServerErrorCheck{Sequence: c.Sequence, Candidate: c.Candidate, Control: c.Control, ExchangeIndex: c.ExchangeIndex, HTTPStatus: c.HTTPStatus, BaseURL: c.BaseURL, Runs: c.Runs, Timeout: c.Timeout, ExtractionRules: c.ExtractionRules}, rep, logger)
	default:
		ok, proof.FormalEvidence, err = t.ConfirmFormal(ctx, c.FormalCheck, rep, logger)
	}
	return ok, proof, err
}

// MinimizeControlled removes preparation steps symmetrically and request fields
// only from the candidate. It keeps the first step, target identity and control
// request intact. Each accepted edit uses full controlled confirmation. A final
// reserved check must succeed before any reduced artifact may be published.
func (t *Triager) MinimizeControlled(ctx context.Context, original ControlledCheck, options MinimizeOptions, rep SessionReplayer, logger zerolog.Logger) (*ControlledMinimizeResult, error) {
	maxChecks := options.MaxChecks
	if maxChecks == 0 {
		maxChecks = 12
	}
	if maxChecks < 3 || maxChecks > 64 || rep == nil {
		return nil, fmt.Errorf("controlled minimization requires a replayer and 3–64 checks")
	}
	limit := options.TimeLimit
	if limit == 0 {
		limit = 30 * time.Second
	}
	if limit < time.Millisecond || limit > 5*time.Minute {
		return nil, fmt.Errorf("invalid minimization time limit")
	}
	idx := original.ExchangeIndex
	controlIdx := idx
	if original.Sequence != nil {
		controlIdx = original.Sequence.ControlIndex
	}
	if idx < 0 || idx >= len(original.Candidate.Entries) || controlIdx < 0 || controlIdx >= len(original.Control.Entries) || len(original.Candidate.Entries) > 256 || len(original.Control.Entries) > 256 || original.Timeout < time.Millisecond ||
		(original.Type != model.FindingTimeout && original.Type != model.FindingServerError && !anomaly.IsFormalType(original.Type)) {
		return nil, fmt.Errorf("invalid controlled minimization target")
	}
	// Refuse oversized artifacts before cloning or repeatedly hashing them.
	bytes := 0
	for _, s := range []model.RecordingSession{original.Candidate, original.Control} {
		for _, ex := range s.Entries {
			bytes += len(ex.Request.BodyB64) + len(ex.Response.BodyB64) + len(ex.Request.Path) + len(ex.Request.Query)
			for _, headers := range []map[string][]string{ex.Request.Headers, ex.Response.Headers} {
				for key, values := range headers {
					bytes += len(key)
					for _, value := range values {
						bytes += len(value)
					}
				}
			}
			if bytes > 16<<20 {
				return nil, fmt.Errorf("controlled minimization input exceeds 16 MiB")
			}
		}
	}
	original = cloneControlledCheck(original)
	info := &model.MinimizationInfo{Verdict: "unchanged", MaxChecks: maxChecks, OriginalSHA256: sessionDigest(original.Candidate)}
	result := &ControlledMinimizeResult{Check: cloneControlledCheck(original), Info: info}
	for i := range original.Candidate.Entries {
		info.KeptOriginalIndices = append(info.KeptOriginalIndices, i)
	}
	// Sequence reductions rebuild the same semantic operator instead of editing wire data.
	if original.Sequence != nil {
		if _, err := stateful.ValidateSequencePair(original.Control.Entries, original.Candidate.Entries, idx, original.Sequence); err != nil {
			return nil, err
		}
	}
	searchCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var searchErr error
	initialized := false
	// The first comparison verifies the input; the last is reserved for the
	// accepted result. Exhaustion stops network activity immediately.
	try := func(candidate ControlledCheck) bool {
		if searchErr != nil || searchCtx.Err() != nil {
			return false
		}
		if info.Checks >= maxChecks-1 {
			info.LimitReached = true
			return false
		}
		if candidate.Sequence == nil && reflect.DeepEqual(serverErrorInputFrom(candidate.Candidate.Entries[candidate.ExchangeIndex]), serverErrorInputFrom(candidate.Control.Entries[candidate.ExchangeIndex])) {
			return false
		}
		if !initialized {
			initialized = true
			info.Checks++
			ok, _, err := t.confirmControlled(searchCtx, original, rep, logger)
			if !ok || err != nil {
				info.Verdict = "original_not_reproduced"
				searchErr = err
				if searchErr == nil {
					searchErr = fmt.Errorf("original criterion no longer reproduces")
				}
				return false
			}
		}
		if info.Checks >= maxChecks-1 {
			info.LimitReached = true
			return false
		}
		info.Checks++
		ok, _, err := t.confirmControlled(searchCtx, candidate, rep, logger)
		if err != nil {
			searchErr = err
			return false
		}
		return ok
	}
	// Remove independent recorded steps while retaining both occurrences of a repeated target.
	if original.Sequence != nil {
		for i := len(result.Check.Control.Entries) - 1; i >= 1; i-- {
			if searchErr != nil || searchCtx.Err() != nil || info.LimitReached {
				break
			}
			current := result.Check
			control, session, target, proof, kept, err := stateful.ReduceSequence(current.Control.Entries, current.Candidate.Entries, current.ExchangeIndex, current.Sequence, i)
			if err != nil {
				continue
			}
			candidate := cloneControlledCheck(current)
			candidate.Control.Entries, candidate.Control.EntryCount = control, len(control)
			candidate.Candidate.Entries, candidate.Candidate.EntryCount = session, len(session)
			candidate.ExchangeIndex, candidate.Sequence = target, proof
			if try(candidate) {
				result.Check, info.Changed = candidate, true
				indices := make([]int, len(kept))
				for j, k := range kept {
					indices[j] = info.KeptOriginalIndices[k]
				}
				info.KeptOriginalIndices = indices
			}
		}
	}
	// The target is never removed. Trailing steps are unnecessary for a
	// prefix-based criterion; they still require controlled acceptance.
	for i := len(result.Check.Candidate.Entries) - 1; original.Sequence == nil && i >= 1; i-- {
		if i == result.Check.ExchangeIndex {
			continue
		}
		if searchErr != nil || searchCtx.Err() != nil || info.LimitReached {
			break
		}
		candidate := cloneControlledCheck(result.Check)
		candidate.Candidate.Entries = append(candidate.Candidate.Entries[:i], candidate.Candidate.Entries[i+1:]...)
		candidate.Candidate.EntryCount = len(candidate.Candidate.Entries)
		if i < candidate.ExchangeIndex {
			candidate.Control.Entries = append(candidate.Control.Entries[:i], candidate.Control.Entries[i+1:]...)
			candidate.ExchangeIndex--
		}
		candidate.Control.Entries = candidate.Control.Entries[:candidate.ExchangeIndex+1]
		candidate.Control.EntryCount = len(candidate.Control.Entries)
		if try(candidate) {
			result.Check = candidate
			info.Changed = true
			info.KeptOriginalIndices = append(info.KeptOriginalIndices[:i], info.KeptOriginalIndices[i+1:]...)
		}
	}
	// Byte-range deletion retains repeated fields, JSON numbers, XML prefixes
	// and multipart headers. No lossy map round-trip or string coercion occurs.
	for original.Sequence == nil && searchErr == nil && searchCtx.Err() == nil && !info.LimitReached {
		c := result.Check
		ex := c.Candidate.Entries[c.ExchangeIndex]
		accepted := false
		for _, field := range []string{"query", "body"} {
			var raw []byte
			var cuts []byteCut
			if field == "query" {
				raw = []byte(ex.Request.Query)
				cuts = formCuts(raw)
			} else {
				if ex.Request.BodyTruncated || ex.Request.HTTP1Framing != "" || len(ex.Request.BodyB64) > 2<<20 {
					continue
				}
				var err error
				raw, err = base64.StdEncoding.DecodeString(ex.Request.BodyB64)
				if err != nil {
					continue
				}
				cuts = bodyCuts(raw, ex.Request)
			}
			for _, cut := range cuts {
				if searchErr != nil || searchCtx.Err() != nil || info.LimitReached {
					break
				}
				// Variables explicitly describe session dependencies. Keep those
				// fields rather than deleting their extraction/substitution input.
				if strings.Contains(string(raw[cut.start:cut.end]), "{{") {
					continue
				}
				data := append(append([]byte(nil), raw[:cut.start]...), raw[cut.end:]...)
				candidate := cloneControlledCheck(c)
				req := &candidate.Candidate.Entries[c.ExchangeIndex].Request
				if field == "query" {
					req.Query = string(data)
				} else {
					req.BodyB64 = base64.StdEncoding.EncodeToString(data)
					for key := range req.Headers {
						if strings.EqualFold(key, "Content-Length") {
							delete(req.Headers, key)
						}
					}
				}
				if try(candidate) {
					result.Check = candidate
					info.Changed = true
					accepted = true
					break
				}
			}
			if accepted {
				break
			}
		}
		if !accepted {
			break
		}
	}
	rollback := func(verdict string) {
		result.Check = cloneControlledCheck(original)
		info.Changed = false
		info.Verdict = verdict
		info.KeptOriginalIndices = nil
		for i := range original.Candidate.Entries {
			info.KeptOriginalIndices = append(info.KeptOriginalIndices, i)
		}
	}
	if searchErr != nil || searchCtx.Err() != nil {
		rollback("incomplete")
		if searchErr != nil {
			return result, searchErr
		}
		return result, searchCtx.Err()
	}
	if info.Changed {
		info.Checks++
		ok, proof, err := t.confirmControlled(searchCtx, result.Check, rep, logger)
		info.TimeoutEvidence, info.ServerErrorEvidence, info.FormalEvidence = proof.TimeoutEvidence, proof.ServerErrorEvidence, proof.FormalEvidence
		if err != nil || !ok {
			rollback("final_check_failed")
			return result, err
		}
		info.Verdict = "minimized"
		// The recorded response belongs to the original request, not this
		// reduced replay. Retain it only in OriginalSession; final proof stores
		// the new observations and hashes rather than mislabelling old bodies.
		for i := range result.Check.Candidate.Entries {
			result.Check.Candidate.Entries[i].Response = model.ResponseData{}
			result.Check.Candidate.Entries[i].DurationMs = 0
		}
		// Exploration validates its abstract model against successful recorded controls.
		// These unchanged requests retain recorded responses; fresh proof is stored separately.
		if result.Check.Sequence == nil {
			for i := range result.Check.Control.Entries {
				result.Check.Control.Entries[i].Response = model.ResponseData{}
				result.Check.Control.Entries[i].DurationMs = 0
			}
		}
		info.ReducedSHA256 = sessionDigest(result.Check.Candidate)
	}
	return result, nil
}

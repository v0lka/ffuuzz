package operations

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"ffuuzz/internal/model"
	"ffuuzz/internal/traffic"
)

// ReproducePrepared is a trusted synchronous capability. The caller owns the
// exact durable claim and its complete task guard before entering this method.
// It never opens a file, reads a source row, queues a job or settles an attempt.
func (s *FindingService) ReproducePrepared(ctx context.Context, input *PreparedFindingArtifact, runs int) (model.ReproductionResult, error) {
	var empty model.ReproductionResult
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if input == nil || input.data == "" || input.metadata.SchemaVersion != 2 {
		return empty, Fail("INVALID_PREPARED_INPUT", "a prepared artifact input is required", KindInvalid)
	}
	// Existing controlled comparisons require at least three runs. Never let
	// their legacy clamp silently exceed the immutable attempt's requested count.
	if runs < 3 || runs > 20 {
		return empty, Fail("INVALID_RUNS", "prepared reproduction requires between 3 and 20 runs", KindUnprocessable)
	}
	guard := traffic.HTTPGuardFromContext(ctx)
	if guard == nil || guard.Context == nil || guard.Lane == nil || guard.Check == nil || guard.Admit == nil || guard.CheckRedirect == nil {
		return empty, Fail("PREPARED_GUARD_REQUIRED", "complete task traffic admission is required", KindInvalid)
	}
	if err := guard.Context.Err(); err != nil {
		return empty, err
	}
	ctx, unbind := traffic.BindHTTPGuardContext(ctx)
	defer unbind()
	if s.cfg.PreparedReproduction == nil || s.coordinator == nil {
		return empty, Fail("UNAVAILABLE", "prepared reproduction is unavailable", KindUnavailable)
	}
	ctx, finish, err := s.coordinator.Control(ctx, "finding", input.metadata.FindingID)
	if err != nil {
		return empty, err
	}
	defer finish()
	// Every invocation owns its maps, slices and pointer fields. Mutations in
	// the consumer cannot affect the sealed bytes or another invocation.
	type preparedPayload model.ArtifactPayload
	var payload preparedPayload
	decoder := json.NewDecoder(strings.NewReader(input.data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&payload) != nil {
		return empty, Fail("INVALID_PREPARED_INPUT", "prepared artifact input is invalid", KindInvalid)
	}
	if s.cfg.MLPaused && isMLFinding(payload.FailureCriterion.Type) {
		return empty, mlPausedError()
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	result, err := s.cfg.PreparedReproduction.RunPreparedReproduction(ctx, model.ArtifactPayload(payload), runs)
	if err == nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return empty, ctxErr
		}
		return result, nil
	}
	for _, cancelled := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, cancelled) {
			return empty, cancelled
		}
	}
	var denied *traffic.HTTPGuardError
	if errors.As(err, &denied) {
		return empty, &preparedReproductionFailure{cause: err, public: &Error{Code: "PREPARED_REPRODUCTION_DENIED", Message: "task traffic admission denied prepared reproduction", Kind: KindUnprocessable}}
	}
	return empty, Fail("PREPARED_REPRODUCTION_FAILED", "prepared reproduction could not complete", KindUnprocessable)
}

// Retain errors.Is categories for the task owner without exposing raw causes
// through Error, Unwrap or PublicError's errors.As traversal.
type preparedReproductionFailure struct {
	cause  error
	public *Error
}

func (e *preparedReproductionFailure) Error() string        { return e.public.Error() }
func (e *preparedReproductionFailure) Is(target error) bool { return errors.Is(e.cause, target) }
func (e *preparedReproductionFailure) As(target any) bool {
	if out, ok := target.(**Error); ok {
		copy := *e.public
		*out = &copy
		return true
	}
	return false
}

package engine

import (
	"context"
	"errors"
	"net/http"
	"sync"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/traffic"
	"github.com/google/uuid"
)

var (
	errPreparedReproductionInvalid = errors.New("prepared reproduction input or traffic guard is invalid")
	errPreparedReproductionRuns    = errors.New("prepared reproduction requires between 3 and 20 comparison runs")
	errPreparedReproductionClosed  = errors.New("prepared reproduction runtime is unavailable")
	errPreparedReproductionFailed  = errors.New("prepared reproduction did not complete")
)

// RunPreparedReproduction consumes caller-owned, already validated private
// input. It uses the existing evaluator without reading source storage/files,
// claiming manual work, publishing attempts or updating finding status.
func (e *Engine) RunPreparedReproduction(ctx context.Context, payload model.ArtifactPayload, runs int) (model.ReproductionResult, error) {
	if err := ctx.Err(); err != nil {
		return model.ReproductionResult{}, err
	}
	// Existing controlled evaluators require at least three comparisons. Never
	// increase an immutable attempt's requested count to their historical floor.
	if runs < 3 || runs > 20 {
		return model.ReproductionResult{}, errPreparedReproductionRuns
	}
	guard := traffic.HTTPGuardFromContext(ctx)
	if e == nil || e.network == nil || guard == nil || guard.Context == nil || guard.Lane == nil || guard.Check == nil || guard.Admit == nil || guard.CheckRedirect == nil || payload.SchemaVersion != model.ArtifactSchemaVersion || payload.FailureCriterion.Type == "" {
		return model.ReproductionResult{}, errPreparedReproductionInvalid
	}
	for _, id := range []string{payload.FindingID, payload.CampaignID, payload.RunID} {
		parsed, err := uuid.Parse(id)
		if err != nil || parsed.String() != id {
			return model.ReproductionResult{}, errPreparedReproductionInvalid
		}
	}
	if guard.Context.Err() != nil {
		return model.ReproductionResult{}, traffic.WrapHTTPGuardError(context.Cause(guard.Context))
	}
	// A denied reservation can also retire its task root. Some legacy evaluator
	// paths then observe context.Canceled first. Retain the actual trusted denial
	// without mutating a guard shared by other attempts or manual replay.
	var denialMu sync.Mutex
	var denial error
	remember := func(err error) error {
		if err != nil {
			denialMu.Lock()
			if denial == nil {
				denial = traffic.WrapHTTPGuardError(err)
			}
			denialMu.Unlock()
		}
		return err
	}
	ownedGuard := *guard
	check, admit, redirect := guard.Check, guard.Admit, guard.CheckRedirect
	ownedGuard.Check = func(checkCtx context.Context, req *http.Request) error { return remember(check(checkCtx, req)) }
	ownedGuard.Admit = func(sendCtx context.Context, req *http.Request) (func(), error) {
		release, err := admit(sendCtx, req)
		return release, remember(err)
	}
	ownedGuard.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		err := redirect(req, via)
		if err == http.ErrUseLastResponse {
			return err
		}
		return remember(err)
	}
	ctx = traffic.WithHTTPGuard(ctx, &ownedGuard)
	// The full application guard must remain attached through session replay,
	// including callers whose original context is not a child of its root.
	guarded, finishGuard := traffic.BindHTTPGuardContext(ctx)
	defer finishGuard()
	work, cancel := context.WithCancel(guarded)
	id := uuid.NewString()
	e.mu.Lock()
	if e.closing {
		e.mu.Unlock()
		cancel()
		return model.ReproductionResult{}, errPreparedReproductionClosed
	}
	if e.preparedReproductions == nil {
		e.preparedReproductions = make(map[string]context.CancelFunc)
	}
	if len(e.preparedReproductions) >= 4096 {
		e.mu.Unlock()
		cancel()
		return model.ReproductionResult{}, errPreparedReproductionClosed
	}
	e.preparedReproductions[id] = cancel
	e.reproduceWG.Add(1)
	e.mu.Unlock()
	defer func() {
		cancel()
		e.mu.Lock()
		delete(e.preparedReproductions, id)
		e.mu.Unlock()
		e.reproduceWG.Done()
	}()
	worker := &ReproduceWorker{
		replayClient: e.replayClient, responseBudget: e.responseBudget,
		logger: e.logger, mlPaused: e.mlPaused, embeddings: e.embeddings,
	}
	job := &reproductionJob{
		ReproduceWorker: worker,
		attempt: model.ReproductionAttempt{FindingID: payload.FindingID, Runs: runs, Status: model.ReproduceFailed,
			Result: model.ReproductionResult{Verdict: "incomplete", Runs: runs, ErrorCode: "REPLAY_FAILED"}},
		preparedTraffic: &replayer.TrafficPolicy{Acquire: e.network.Acquire},
	}
	finding := &model.Finding{ID: payload.FindingID, CampaignID: payload.CampaignID, RunID: payload.RunID, Type: payload.FailureCriterion.Type}
	if !e.mlPaused || !anomaly.IsMLType(finding.Type) {
		job.evaluatePayload(work, finding, payload, runs)
	}
	fail := func(err error) (model.ReproductionResult, error) {
		job.failJob(work, finding.ID)
		job.attempt.Result.Verdict = "incomplete"
		return job.attempt.Result, err
	}
	denialMu.Lock()
	guardDenial := denial
	denialMu.Unlock()
	if guardDenial != nil {
		return fail(guardDenial)
	}
	var guardedErr *traffic.HTTPGuardError
	if errors.As(job.executionErr, &guardedErr) {
		return fail(job.executionErr)
	}
	if work.Err() != nil {
		return fail(context.Cause(work))
	}
	if job.executionErr != nil {
		for _, cancellation := range []error{context.Canceled, context.DeadlineExceeded} {
			if errors.Is(job.executionErr, cancellation) {
				return fail(cancellation)
			}
		}
		return fail(errPreparedReproductionFailed)
	}
	if job.attempt.Status == model.ReproduceFailed {
		return job.attempt.Result, errPreparedReproductionFailed
	}
	return job.attempt.Result, nil
}

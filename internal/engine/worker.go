package engine

import (
	"context"

	"github.com/rs/zerolog"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/model"
)

// SeedTask is a unit of work for a fuzzing worker.
//
// When SessionMode is false (the default), the worker mutates only the
// exchange at index TargetExchange and replays the rest verbatim. This
// preserves session state (cookies, CSRF tokens) while letting the scheduler
// target a single endpoint. TargetEndpoint identifies that endpoint for the
// EndpointPlanner reward path; it is informational and may be the zero Key
// for tasks that bypass the planner.
//
// When SessionMode is true, the worker mutates every exchange in the session
// and may invoke the sequence mutator. TargetExchange is ignored in this
// mode.
type SeedTask struct {
	sessionIndex   int // source index; queue carries only metadata for streamed corpora
	Session        model.RecordingSession
	MutationSeed   int64
	TargetEndpoint endpoint.Key
	TargetExchange int
	SessionMode    bool
}

// Worker owns one task lease and coordinates independently scoped processing stages.
type Worker struct {
	source             corpus.Source
	onCorpusError      func(error)
	onPersistenceError func(error)
	id                 int
	preparer           casePreparer
	observer           caseObserver
	verifier           caseVerifier
	accounting         *caseAccounting
	execution          *executionTracker
	logger             zerolog.Logger
}

func (w *Worker) processTask(ctx context.Context, task SeedTask) {
	w.execution.taskStarted()
	failed := true
	defer func() { w.execution.taskFinished(failed) }()
	if w.source != nil {
		session, release, err := w.source.Borrow(ctx, task.sessionIndex)
		if err != nil {
			if ctx.Err() == nil {
				w.logger.Error().Msg("corpus snapshot read failed")
				if w.onCorpusError != nil {
					w.onCorpusError(err)
				}
			}
			return
		}
		defer release()
		task.Session = session
	}

	// Preparation owns mutation data; this scope owns the borrowed corpus lease.
	candidate, err := w.preparer.prepare(ctx, task)
	if err != nil {
		if ctx.Err() == nil {
			w.logger.Error().Msg("stateful recording exceeds preparation limits")
			if w.onCorpusError != nil {
				w.onCorpusError(err)
			}
		}
		return
	}
	if candidate == nil {
		failed = ctx.Err() != nil
		return
	}
	defer candidate.close()

	// Observation credits only sent traffic; verification owns controlled replays.
	observed := w.observer.observeCase(ctx, candidate)
	defer model.ReleaseExchangeResults(observed.results)
	failed = observed.failed
	if observed.err != nil {
		return
	}
	if !w.verifier.inspectCase(ctx, candidate, observed) {
		failed = true
		return
	}
	if err := w.accounting.recordCompletedTask(ctx, task); err != nil {
		failed = true
		w.onPersistenceError(err)
	}
}

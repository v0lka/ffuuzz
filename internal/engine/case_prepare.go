package engine

import (
	"context"
	"math/rand"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/stateful"
)

// casePreparer receives generation dependencies and cannot access stores or replay.
type casePreparer struct {
	pipeline            *mutate.Pipeline
	seqMutator          *mutate.SeqMutator
	dependencyInference bool
	stopRedirect        bool
	keepMLControl       bool
	timeout             time.Duration
	execution           *executionTracker
}

// preparedCase owns candidate bytes and attribution until verification finishes.
// The caller keeps its borrowed corpus lease until this case has been closed.
type preparedCase struct {
	task        SeedTask
	session     model.RecordingSession
	originals   []model.Exchange
	operators   [][]string
	sequenceOps []string
	trace       *model.MutationTrace
	sequence    *model.SequenceCriterion
	control     *model.RecordingSession
	mlControl   model.RecordingSession
	probe       *stateful.Probe
	timeout     time.Duration
}

// An exhausted state frontier is an intentional skip, represented by nil, nil.
func (p *casePreparer) prepare(ctx context.Context, task SeedTask) (*preparedCase, error) {
	rng := rand.New(rand.NewSource(task.MutationSeed))

	// Apply sequence mutation only in session-mode tasks. Targeted (per-
	// endpoint) tasks must preserve the recorded sequence so non-target
	// exchanges replay verbatim and provide the state context (cookies,
	// CSRF, auth) the target exchange depends on.
	entries := task.Session.Entries
	// Infer after borrowing a seed; the sealed corpus and other workers stay untouched.
	if p.dependencyInference {
		prepared, _, err := stateful.Prepare(ctx, entries, task.Session.ID)
		if err != nil {
			return nil, err
		}
		entries = prepared
	}
	var seqOps []string
	// Preserve the prepared original prefix before sequence or payload mutation.
	mlControl := task.Session
	if p.keepMLControl {
		mlControl.Entries = make([]model.Exchange, len(entries))
		for i, ex := range entries {
			mlControl.Entries[i] = model.CloneExchange(ex)
		}
	}
	var seqChanges []model.MutationChange
	var sequencePlan *model.SequenceCriterion
	var explorationProbe *stateful.Probe
	var sequenceControl *model.RecordingSession
	if p.dependencyInference && task.SessionMode && p.seqMutator != nil {
		// Keep redirect policy identical in the untouched control and every reordered step.
		if p.stopRedirect {
			for i := range entries {
				entries[i].ReplayState.StopRedirect = true
			}
		}
		control := task.Session
		control.Entries = entries
		sequenceControl = &control
	}
	if task.SessionMode && p.seqMutator != nil && (len(entries) > 1 || p.seqMutator.Explorer != nil) {
		result := p.seqMutator.MutateContext(ctx, entries, rng, p.pipeline.Intensity())
		p.execution.mutation(result.Status)
		// An exhausted frontier sends no fallback traffic and never becomes a payload probe.
		if result.ExplorationSelected && result.Status != mutate.MutationApplied {
			return nil, nil
		}
		explorationProbe = result.Exploration
		entries = result.Exchanges
		seqOps = result.Operators
		seqChanges = model.CloneMutationChanges(result.Changes)
		if result.Status == mutate.MutationApplied {
			sequencePlan = result.Sequence
		}
	}

	// Preserve each exchange's original request and operator chain for finding attribution.
	// Targeted tasks mutate only the selected exchange; other steps retain replay context.
	mutatedEntries := make([]model.Exchange, len(entries))
	originalEntries := make([]model.Exchange, len(entries))
	opsByExchange := make([][]string, len(entries))
	trace := &model.MutationTrace{Version: 1, Stage: "generated_candidate", RequestIDs: make([]string, len(entries)), ChangesByExchange: make([][]model.MutationChange, len(entries)), SequenceChanges: seqChanges}
	for i, ex := range entries {
		trace.RequestIDs[i] = ex.RequestID
		// Prepare replay flags before freezing the independent diff baseline.
		mutationInput := model.CloneExchange(ex)
		if p.stopRedirect && (task.SessionMode || i == task.TargetExchange) {
			if mutationInput.ReplayState == nil {
				mutationInput.ReplayState = &model.ReplayState{}
			} else {
				state := *mutationInput.ReplayState
				mutationInput.ReplayState = &state
			}
			mutationInput.ReplayState.StopRedirect = true
		}
		originalEntries[i] = model.CloneExchange(mutationInput)
		if sequencePlan == nil && (task.SessionMode || i == task.TargetExchange) {
			result := p.pipeline.Mutate(mutationInput, rng, p.pipeline.Intensity())
			mutatedEntries[i] = result.Exchange
			opsByExchange[i] = result.Operators
			trace.ChangesByExchange[i] = model.CloneMutationChanges(result.Changes)
			p.execution.mutation(result.Status)
		} else {
			mutatedEntries[i] = mutationInput
		}
	}

	// The candidate owns its exchange slice while retaining recording metadata.
	mutatedSession := task.Session
	mutatedSession.Entries = mutatedEntries
	mutatedSession.EntryCount = len(mutatedEntries)
	return &preparedCase{task: task, session: mutatedSession, originals: originalEntries,
		operators: opsByExchange, sequenceOps: seqOps, trace: trace, sequence: sequencePlan,
		control: sequenceControl, mlControl: mlControl, probe: explorationProbe, timeout: p.timeout}, nil
}

// Release the exploration reservation before the caller releases its corpus lease.
func (c *preparedCase) close() {
	if c.probe != nil {
		c.probe.Close()
	}
}

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

type preparedAttemptJournalStub func(context.Context, string, string) (*contract.ReproductionAttempt, error)

func (f preparedAttemptJournalStub) GetReproductionAttempt(ctx context.Context, task, attempt string) (*contract.ReproductionAttempt, error) {
	return f(ctx, task, attempt)
}

type preparedAttemptRunnerStub func(context.Context, *operations.PreparedFindingArtifact, int) (model.ReproductionResult, error)

func (f preparedAttemptRunnerStub) ReproducePrepared(ctx context.Context, input *operations.PreparedFindingArtifact, runs int) (model.ReproductionResult, error) {
	return f(ctx, input, runs)
}

func preparedAttemptExecutionFixture(t *testing.T) (attemptInputPreparationFixture, *preparedAttemptInput, contract.ReproductionAttempt) {
	t.Helper()
	f := newAttemptInputPreparationFixture(t)
	p, err := newAttemptArtifactPreparer(f.service, f.ops.FindingService)
	if err != nil {
		t.Fatal(err)
	}
	record := f.store.record
	input, err := p.Prepare(context.Background(), record.Owner.TaskID, record.ID)
	if err != nil {
		t.Fatal(err)
	}
	record.State, record.CancelRequested, record.ClaimID, record.Runs = contract.AttemptRunning, false, uuid.NewString(), 3
	return f, input, record
}

func TestPreparedAttemptExecutionTransfersExactInputAndOwnedCountWithoutReopening(t *testing.T) {
	f, input, record := preparedAttemptExecutionFixture(t)
	if err := os.Remove(filepath.Join(f.dir, f.receipts.row.FilePath)); err != nil {
		t.Fatal(err)
	}
	bound, cancel := context.WithCancel(context.Background())
	defer cancel()
	loads, calls := 0, 0
	owner := preparedAttemptJournalStub(func(_ context.Context, task, attempt string) (*contract.ReproductionAttempt, error) {
		loads++
		if task != input.Metadata().TaskID || attempt != input.Metadata().AttemptID {
			t.Fatal("changed journal identity")
		}
		return &record, nil
	})
	executor, err := newPreparedAttemptExecutor(owner, preparedAttemptRunnerStub(func(ctx context.Context, got *operations.PreparedFindingArtifact, runs int) (model.ReproductionResult, error) {
		calls++
		if ctx != bound || ctx.Err() != nil || got != input.artifact || runs != 3 || got.Metadata() != input.Metadata().Artifact {
			t.Fatal("sealed input, owned count or independent context lost")
		}
		return model.ReproductionResult{Verdict: "not_reproduced", Runs: runs, CompletedRuns: runs}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	beforeView, beforeRecord := rolePipelineJSON(t, f.store.view), rolePipelineJSON(t, f.store.record)
	saved, err := executor.executionRecord(context.Background(), input, record.ClaimID)
	if err != nil {
		t.Fatal(err)
	}
	result, err := executor.runnerFor(input)(bound, saved.Runs)
	if err != nil || result.Runs != 3 || result.Verdict != "not_reproduced" || loads != 1 || calls != 1 {
		t.Fatal(result, err, loads, calls)
	}
	if f.findings.reads != 1 || f.receipts.reads != 1 || string(beforeView) != string(rolePipelineJSON(t, f.store.view)) || string(beforeRecord) != string(rolePipelineJSON(t, f.store.record)) {
		t.Fatal("execution reopened the input or wrote attempt state")
	}
}

func TestPreparedAttemptExecutionRejectsChangedOwnershipSourceAndCountBeforeBinding(t *testing.T) {
	_, input, record := preparedAttemptExecutionFixture(t)
	for _, test := range []struct {
		name   string
		change func(*contract.ReproductionAttempt)
		want   error
	}{
		{"owner", func(r *contract.ReproductionAttempt) { r.Owner.TaskID = uuid.NewString() }, contract.ErrPermission},
		{"attempt", func(r *contract.ReproductionAttempt) { r.ID = uuid.NewString() }, contract.ErrPermission},
		{"claim", func(r *contract.ReproductionAttempt) { r.ClaimID = uuid.NewString() }, contract.ErrPermission},
		{"state", func(r *contract.ReproductionAttempt) { r.State = contract.AttemptCompleted }, contract.ErrPermission},
		{"cancel", func(r *contract.ReproductionAttempt) { r.CancelRequested = true }, contract.ErrStopped},
		{"digest", func(r *contract.ReproductionAttempt) { r.Source.ArtifactSHA256 = strings.Repeat("a", 64) }, contract.ErrPermission},
		{"size", func(r *contract.ReproductionAttempt) { r.Source.ArtifactSizeBytes++ }, contract.ErrPermission},
		{"historical run", func(r *contract.ReproductionAttempt) { r.Source.ArtifactRunID = r.Source.OccurrenceRunID }, contract.ErrPermission},
		{"one run", func(r *contract.ReproductionAttempt) { r.Runs = 1 }, contract.ErrInvalid},
		{"two runs", func(r *contract.ReproductionAttempt) { r.Runs = 2 }, contract.ErrInvalid},
		{"too many runs", func(r *contract.ReproductionAttempt) { r.Runs = 21 }, contract.ErrInvalid},
	} {
		t.Run(test.name, func(t *testing.T) {
			changed := record
			test.change(&changed)
			executor, err := newPreparedAttemptExecutor(preparedAttemptJournalStub(func(context.Context, string, string) (*contract.ReproductionAttempt, error) {
				return &changed, nil
			}), preparedAttemptRunnerStub(func(context.Context, *operations.PreparedFindingArtifact, int) (model.ReproductionResult, error) {
				t.Fatal("invalid claim/source reached consumer")
				return model.ReproductionResult{}, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := executor.executionRecord(context.Background(), input, record.ClaimID); err != test.want {
				t.Fatal(err)
			}
		})
	}
}

func TestPreparedAttemptRunnerPreservesSafeFailureCategories(t *testing.T) {
	_, input, _ := preparedAttemptExecutionFixture(t)
	for _, test := range []struct {
		name string
		err  error
		want error
	}{
		{"known", fmt.Errorf("private quota detail: %w", contract.ErrBudget), contract.ErrBudget},
		{"unknown", errors.New("private transport detail"), contract.ErrRoleUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			executor := preparedAttemptExecutor{runner: preparedAttemptRunnerStub(func(context.Context, *operations.PreparedFindingArtifact, int) (model.ReproductionResult, error) {
				return model.ReproductionResult{}, test.err
			})}
			result, err := executor.runnerFor(input)(context.Background(), 3)
			if err != test.want || result.Verdict != "" {
				t.Fatal("evaluator error escaped its safe category", result, err)
			}
		})
	}
}

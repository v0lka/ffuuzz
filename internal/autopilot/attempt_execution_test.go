package autopilot

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/traffic"
)

func executedAttemptRequest(task string, record *contract.ReproductionAttempt) ExecuteAttemptRequest {
	return ExecuteAttemptRequest{TaskID: task, AttemptID: record.ID, ClaimID: record.ClaimID}
}

func TestExecuteAttemptFailureCannotBecomeNegativeObservation(t *testing.T) {
	for _, test := range []struct {
		name  string
		err   error
		state contract.AttemptState
		code  string
	}{
		{"cancelled", context.Canceled, contract.AttemptCancelled, "CANCELLED"},
		{"stopped", contract.ErrStopped, contract.AttemptCancelled, "CANCELLED"},
		{"deadline", context.DeadlineExceeded, contract.AttemptFailed, "DEADLINE_EXCEEDED"},
		{"budget", contract.ErrBudget, contract.AttemptFailed, "BUDGET_EXHAUSTED"},
		{"permission", contract.ErrPermission, contract.AttemptFailed, "PERMISSION_DENIED"},
		{"invalid", contract.ErrInvalid, contract.AttemptFailed, "INVALID_EXECUTION_RESULT"},
		{"closed", contract.ErrClosed, contract.AttemptInterrupted, "PROCESS_INTERRUPTED"},
		{"interrupted", contract.ErrInterrupted, contract.AttemptInterrupted, "PROCESS_INTERRUPTED"},
		{"private_error", errors.New("PRIVATE_REQUEST_AND_CREDENTIALS"), contract.AttemptFailed, "EXECUTION_FAILED"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, _, _, record := claimedAttemptTraffic(t)
			calls := 0
			got, err := f.service.ExecuteReproductionAttempt(context.Background(), executedAttemptRequest(f.id, record), func(ctx context.Context, runs int) (contract.AttemptResult, error) {
				calls++
				if traffic.HTTPGuardFromContext(ctx) == nil || runs != record.Runs {
					t.Error("consumer did not receive the exact admitted attempt")
				}
				return contract.AttemptResult{Verdict: "not_reproduced", CompletionReason: "completed", Runs: runs, CompletedRuns: runs}, test.err
			})
			if err != nil || got == nil || calls != 1 || got.State != test.state || got.Result.Verdict != "unknown" || got.Result.ErrorCode != test.code || got.Result.CompletedRuns != 0 || got.Result.Samples != nil || !contract.ValidAttemptResult(got.State, record.Runs, got.Result) {
				t.Fatal("failed execution manufactured detector facts", got, err, calls)
			}
			if got.Owner != record.Owner || got.Source != record.Source || got.ClaimID != record.ClaimID {
				t.Fatal("execution changed immutable identity")
			}
		})
	}
}

func TestExecuteAttemptRejectsLateSuccessAfterCancellation(t *testing.T) {
	f, _, _, record := claimedAttemptTraffic(t)
	got, err := f.service.ExecuteReproductionAttempt(context.Background(), executedAttemptRequest(f.id, record), func(ctx context.Context, runs int) (contract.AttemptResult, error) {
		if _, err := f.service.CancelReproductionAttempt(context.Background(), AttemptRequest{Command: f.cmd("cancel-consumer"), AttemptID: record.ID}); err != nil {
			t.Fatal(err)
		}
		<-ctx.Done()
		return contract.AttemptResult{Verdict: "not_reproduced", CompletionReason: "completed", Runs: runs, CompletedRuns: runs}, nil
	})
	if err != nil || got.State != contract.AttemptCancelled || got.Result.Verdict != "unknown" || !got.CancelRequested || got.Result.CompletedRuns != 0 {
		t.Fatal("late consumer success hid accepted cancellation", got, err)
	}
}

func TestExecuteAttemptPanicAndMalformedResultAreSafeFailures(t *testing.T) {
	for _, mode := range []string{"panic", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			f, _, _, record := claimedAttemptTraffic(t)
			got, err := f.service.ExecuteReproductionAttempt(context.Background(), executedAttemptRequest(f.id, record), func(_ context.Context, runs int) (contract.AttemptResult, error) {
				if mode == "panic" {
					panic("PRIVATE_PANIC_CONTENT")
				}
				return contract.AttemptResult{Verdict: "not_reproduced", CompletionReason: "completed", Runs: runs, CompletedRuns: runs + 1}, nil
			})
			if err != nil || got.State != contract.AttemptFailed || got.Result.Verdict != "unknown" || strings.Contains(got.Result.ErrorCode, "PRIVATE") {
				t.Fatal("unsafe consumer output reached the journal", got, err)
			}
		})
	}
}

func TestExecuteAttemptPreBindCancellationRetainsUnresolvedClaim(t *testing.T) {
	f, ledger, _, record := claimedAttemptTraffic(t)
	if _, err := f.service.CancelReproductionAttempt(context.Background(), AttemptRequest{Command: f.cmd("cancel-before-execution"), AttemptID: record.ID}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	got, err := f.service.ExecuteReproductionAttempt(context.Background(), executedAttemptRequest(f.id, record), func(context.Context, int) (contract.AttemptResult, error) {
		calls++
		return contract.AttemptResult{}, nil
	})
	if got != nil || !errors.Is(err, contract.ErrStopped) || calls != 0 {
		t.Fatal("cancelled claim admitted execution", got, err, calls)
	}
	retained, err := ledger.GetAttempt(context.Background(), f.id, record.ID)
	if err != nil || retained.State != contract.AttemptRunning || !retained.CancelRequested || retained.Result.Verdict != "unknown" || !retained.FinishedAt.IsZero() {
		t.Fatal("pre-bind rejection manufactured terminal settlement", retained, err)
	}
}

type revisionExecutionStore struct {
	*attemptMemoryStore
	before func()
	once   sync.Once
}

func (s *revisionExecutionStore) SaveAttempt(ctx context.Context, in contract.AttemptWrite) (contract.Receipt, error) {
	if in.Attempt.State.Terminal() {
		s.once.Do(s.before)
	}
	return s.attemptMemoryStore.SaveAttempt(ctx, in)
}

func TestExecuteAttemptCASRetryDoesNotRepeatConsumer(t *testing.T) {
	f, ledger, _, record := claimedAttemptTraffic(t)
	f.service.attempts = &revisionExecutionStore{attemptMemoryStore: ledger, before: func() {
		if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("concurrent-message"), Text: "An independent task update"}); err != nil {
			t.Fatal(err)
		}
	}}
	calls := 0
	got, err := f.service.ExecuteReproductionAttempt(context.Background(), executedAttemptRequest(f.id, record), func(_ context.Context, runs int) (contract.AttemptResult, error) {
		calls++
		return contract.AttemptResult{Verdict: "not_reproduced", CompletionReason: "completed", Runs: runs, CompletedRuns: runs}, nil
	})
	if err != nil || got.State != contract.AttemptCompleted || calls != 1 {
		t.Fatal("task revision conflict repeated or lost execution", got, err, calls)
	}
}

type gatedExecutionStore struct {
	*attemptMemoryStore
	entered chan struct{}
	allow   chan struct{}
	once    sync.Once
}

func (s *gatedExecutionStore) SaveAttempt(ctx context.Context, in contract.AttemptWrite) (contract.Receipt, error) {
	if in.Attempt.State.Terminal() {
		s.once.Do(func() { close(s.entered) })
		select {
		case <-s.allow:
		case <-ctx.Done():
			return contract.Receipt{}, ctx.Err()
		}
	}
	return s.attemptMemoryStore.SaveAttempt(ctx, in)
}

func TestExecuteAttemptShutdownDrainsTerminalPersistence(t *testing.T) {
	f, ledger, _, record := claimedAttemptTraffic(t)
	store := &gatedExecutionStore{attemptMemoryStore: ledger, entered: make(chan struct{}), allow: make(chan struct{})}
	f.service.attempts = store
	release := sync.OnceFunc(func() { close(store.allow) })
	defer release()
	completed := make(chan error, 1)
	go func() {
		_, err := f.service.ExecuteReproductionAttempt(context.Background(), executedAttemptRequest(f.id, record), func(_ context.Context, runs int) (contract.AttemptResult, error) {
			return contract.AttemptResult{Verdict: "not_reproduced", CompletionReason: "completed", Runs: runs, CompletedRuns: runs}, nil
		})
		completed <- err
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	select {
	case <-store.entered:
	case <-ctx.Done():
		t.Fatal("execution did not reach terminal persistence")
	}
	f.service.BeginShutdown()
	select {
	case <-f.service.done:
		t.Fatal("shutdown released ownership before the terminal write finished")
	default:
	}
	retained, err := ledger.GetAttempt(ctx, f.id, record.ID)
	if err != nil || retained.State != contract.AttemptRunning || retained.Result.Verdict != "unknown" {
		t.Fatal("blocked persistence manufactured terminal facts", retained, err)
	}
	release()
	select {
	case err := <-completed:
		if err != nil {
			t.Fatal("shutdown prevented admitted result persistence", err)
		}
	case <-ctx.Done():
		t.Fatal("terminal persistence did not finish")
	}
	if err := f.service.Close(ctx); err != nil {
		t.Fatal(err)
	}
	retained, err = ledger.GetAttempt(ctx, f.id, record.ID)
	if err != nil || retained.State != contract.AttemptCompleted || retained.Result.Verdict != "not_reproduced" || retained.Source != record.Source {
		t.Fatal("complete pre-shutdown facts were lost", retained, err)
	}
}

func TestExecutedAttemptResultOwnsSamples(t *testing.T) {
	matched := true
	original := contract.AttemptResult{Samples: []contract.AttemptSample{{Matched: &matched}}}
	copy := copyExecutedAttemptResult(original)
	if !reflect.DeepEqual(original, copy) {
		t.Fatal("copy changed factual measurements")
	}
	matched = false
	original.Samples[0].Outcome = "changed"
	if !*copy.Samples[0].Matched || copy.Samples[0].Outcome != "" {
		t.Fatal("accepted facts alias the consumer")
	}
}

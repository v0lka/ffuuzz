package operations

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/model"
)

func TestOperationStateAndAtomicLedgerTransitions(t *testing.T) {
	tests := []struct {
		status  string
		state   model.JobState
		sources []string
	}{
		{"QUEUED", model.JobQueued, []string{}},
		{"RUNNING", model.JobRunning, []string{"QUEUED"}},
		{"COMPLETED", model.JobCompleted, []string{"QUEUED", "RUNNING"}},
		{"FAILED", model.JobFailed, []string{"QUEUED", "RUNNING"}},
		{"INTERRUPTED", model.JobInterrupted, []string{"QUEUED", "RUNNING"}},
		{"completed", "", []string{}},
		{"SUCCEEDED", "", []string{}},
		{"", "", []string{}},
	}
	for _, tc := range tests {
		o := Operation{Status: tc.status}
		if o.State() != tc.state || !reflect.DeepEqual(o.TransitionSources(), tc.sources) {
			t.Fatalf("%+v", tc)
		}
	}
	for _, terminal := range []string{"COMPLETED", "FAILED", "INTERRUPTED"} {
		t.Run(terminal, func(t *testing.T) {
			l := NewMemoryLedger()
			o, err := newOperation("key", "fixture", nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := l.Claim(context.Background(), o); err != nil {
				t.Fatal(err)
			}
			o.Status = "RUNNING"
			if err := l.Update(context.Background(), o); err != nil {
				t.Fatal(err)
			}
			o.Status, o.ResourceID, o.ErrorCode, o.Result = terminal, "resource", "CODE", []byte(`{"value":1}`)
			if err := l.Update(context.Background(), o); err != nil {
				t.Fatal(err)
			}
			if err := l.Update(context.Background(), o); err != nil {
				t.Fatalf("identical persistence retry: %v", err)
			}
			for _, change := range []func(*Operation){
				func(o *Operation) { o.Status = "RUNNING" },
				func(o *Operation) {
					o.Status = "FAILED"
					if terminal == "FAILED" {
						o.Status = "COMPLETED"
					}
				},
				func(o *Operation) { o.ResourceID = "other" },
				func(o *Operation) { o.ErrorCode = "OTHER" },
				func(o *Operation) { o.Result = []byte(`{"value":2}`) },
			} {
				late := o
				change(&late)
				if err := l.Update(context.Background(), late); PublicError(err).Code != "OPERATION_STATE_CONFLICT" {
					t.Fatalf("late update accepted: %+v / %v", late, err)
				}
			}
			got, err := l.Get(context.Background(), o.ID)
			if err != nil || !reflect.DeepEqual(*got, o) {
				t.Fatalf("receipt changed: %+v / %v", got, err)
			}
			duplicate, created, err := l.Claim(context.Background(), o)
			if err != nil || created || duplicate.Status != terminal {
				t.Fatal(duplicate, created, err)
			}
		})
	}
}

func TestLateOperationCompletionCannotOverwriteInterruption(t *testing.T) {
	ledger := NewMemoryLedger()
	entered, release := make(chan struct{}), make(chan struct{})
	failures := make(chan error, 1)
	var calls atomic.Int32
	s := NewEphemeral(Config{Ledger: ledger, OnBackgroundError: func(err error) { failures <- err }})
	defer func() { _ = s.Close(context.Background()) }()
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	run := func(context.Context) (string, error) {
		calls.Add(1)
		close(entered)
		<-release
		return "late-resource", nil
	}
	o, err := s.Submit(context.Background(), "late-completion", "fixture", nil, run)
	if err != nil {
		t.Fatal(err)
	}
	waitBatchSignal(t, entered)
	recovered, err := ledger.Get(context.Background(), o.ID)
	if err != nil {
		t.Fatal(err)
	}
	recovered.Status, recovered.ErrorCode = "INTERRUPTED", "RESTARTED"
	if err := ledger.Update(context.Background(), *recovered); err != nil {
		t.Fatal(err)
	}
	unblock()
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-failures:
		if PublicError(err).Code != "OPERATION_STATE_CONFLICT" {
			t.Fatal(err)
		}
	default:
		t.Fatal("missing persistence conflict")
	}
	retained, err := ledger.Get(context.Background(), o.ID)
	if err != nil || retained.Status != "INTERRUPTED" || retained.ErrorCode != "RESTARTED" || retained.ResourceID != "" {
		t.Fatal(retained, err)
	}
	next := NewEphemeral(Config{Ledger: ledger})
	defer func() { _ = next.Close(context.Background()) }()
	duplicate, err := next.Submit(context.Background(), "late-completion", "fixture", nil, run)
	if err != nil || duplicate.Status != "INTERRUPTED" || calls.Load() != 1 {
		t.Fatal(duplicate, err, calls.Load())
	}
}

func TestAnalysisFailureCodes(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{context.Canceled, "CANCELED"},
		{context.DeadlineExceeded, "TIMEOUT"},
		{errors.New("private provider error"), "OPERATION_FAILED"},
		{Fail("LLM_EMPTY", "empty", KindBadUpstream), "LLM_EMPTY"},
		{Fail("private/value", "private", KindInternal), "ANALYSIS_FAILED"},
	} {
		if got := analysisFailureCode(tc.err); got != tc.code {
			t.Fatalf("got %q, want %q", got, tc.code)
		}
	}
}

type uncertainCompletionLedger struct {
	*MemoryLedger
	terminalWrites atomic.Int32
}

func (l *uncertainCompletionLedger) Update(ctx context.Context, o Operation) error {
	if err := l.MemoryLedger.Update(ctx, o); err != nil {
		return err
	}
	if o.Status == "COMPLETED" && l.terminalWrites.Add(1) == 1 {
		return errors.New("acknowledgement lost after commit")
	}
	return nil
}

func TestCommittedReceiptCanBeRetriedWithoutRepeatingEffect(t *testing.T) {
	ledger := &uncertainCompletionLedger{MemoryLedger: NewMemoryLedger()}
	s := NewEphemeral(Config{Ledger: ledger})
	defer func() { _ = s.Close(context.Background()) }()
	ran := make(chan struct{})
	var calls atomic.Int32
	o, err := s.SubmitResult(context.Background(), "uncertain-write", "fixture", nil, func(context.Context) (string, any, error) {
		calls.Add(1)
		close(ran)
		return "resource", map[string]int{"imported": 1}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	waitBatchSignal(t, ran)
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err := ledger.Get(context.Background(), o.ID)
	if err != nil || got.Status != "COMPLETED" || got.ResourceID != "resource" || string(got.Result) != `{"imported":1}` || calls.Load() != 1 || ledger.terminalWrites.Load() != 2 {
		t.Fatal(got, err, calls.Load(), ledger.terminalWrites.Load())
	}
}

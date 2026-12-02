package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
)

func attemptLifecycleHost(t *testing.T, f *attemptE2EFixture, service *autopilot.TaskService) *autopilot.AttemptHost {
	t.Helper()
	preparer, err := newAttemptArtifactPreparer(service, f.ops.FindingService)
	if err != nil {
		t.Fatal(err)
	}
	executor, err := newPreparedAttemptExecutor(service, f.ops.FindingService)
	if err != nil {
		t.Fatal(err)
	}
	host, err := autopilotAttemptHost(service, preparer, executor)
	if err != nil {
		t.Fatal(err)
	}
	return host
}

func attemptLifecycleWait(t *testing.T, service *autopilot.TaskService, task, attempt string) *contract.ReproductionAttempt {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	record, err := service.WaitReproductionAttempt(ctx, autopilot.WaitAttemptRequest{TaskID: task, AttemptID: attempt, Wait: 10 * time.Second})
	if err != nil || record == nil || !record.State.Terminal() {
		t.Fatal("owned lifecycle did not reach its durable outcome", record, err)
	}
	return record
}

func attemptLifecycleAssertCompleted(t *testing.T, f *attemptE2EFixture, record *contract.ReproductionAttempt) {
	t.Helper()
	original := f.attempt
	if record == nil || record.State != contract.AttemptCompleted || record.Result.Verdict != "reproduced" || record.Result.CompletedRuns != 3 || record.Result.MatchedRuns != 3 || record.Result.HealthyControls != 6 || len(record.Result.Samples) != 9 || record.Owner != original.Owner || record.Source != original.Source || record.Runs != original.Runs || record.Epoch != original.Epoch || !record.CreatedAt.Equal(original.CreatedAt) || !canonicalReconID(record.ClaimID) || record.StartedAt.IsZero() {
		t.Fatal("reserved lifecycle lost its exact ownership or factual measurements", record)
	}
	f.attempt = record
	attemptSettlementAssertTerminal(t, f, contract.AttemptCompleted, "reproduced", "")
	attemptE2EAssertAccounting(t, f, 9)
}

func attemptLifecycleGateFirstResponse(f *attemptE2EFixture) (<-chan struct{}, func()) {
	started, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	f.transport = func(request *http.Request) (*http.Response, error) {
		status := http.StatusOK
		if request.URL.RawQuery == "trigger" {
			status = http.StatusInternalServerError
		}
		response := attemptE2EResponse(request, status)
		if f.sends.Load() == 1 {
			response.Body = io.NopCloser(&attemptE2EGatedReader{ctx: request.Context(), reader: bytes.NewReader([]byte("original control")), started: started, resume: resume})
		}
		return response, nil
	}
	return started, release
}

func TestPreparedAttemptLifecycleConcurrentStartClaimsAndExecutesOnce(t *testing.T) {
	f := newAttemptE2EFixtureWithOptions(t, attemptE2EOptions{reserveOnly: true})
	host := attemptLifecycleHost(t, f, f.service)
	started, release := attemptLifecycleGateFirstResponse(f)
	defer release()
	req := autopilot.StartAttemptRequest{TaskID: f.task, AttemptID: f.attempt.ID}
	const observers = 16
	begin := make(chan struct{})
	type observation struct {
		record *contract.ReproductionAttempt
		err    error
	}
	results := make(chan observation, observers)
	for i := 0; i < observers; i++ {
		go func() {
			<-begin
			record, err := host.Start(context.Background(), req)
			results <- observation{record, err}
		}()
	}
	close(begin)
	for i := 0; i < observers; i++ {
		select {
		case observed := <-results:
			if observed.err != nil || observed.record == nil || observed.record.ID != f.attempt.ID || observed.record.Owner != f.attempt.Owner || observed.record.Source != f.source {
				t.Fatal("concurrent start lost the accepted attempt identity", observed.record, observed.err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("start waited for the accepted execution")
		}
	}
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("accepted lifecycle did not reach the guarded evaluator")
	}
	view, err := f.service.Get(context.Background(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	claims := 0
	for _, event := range view.Document.Events {
		if event.Kind == "reproduction_claimed" && event.EntityID == f.attempt.ID {
			claims++
		}
	}
	if claims != 1 || f.sends.Load() != 1 {
		t.Fatal("concurrent observers claimed or executed the attempt more than once", claims, f.sends.Load())
	}
	release()
	record := attemptLifecycleWait(t, f.service, f.task, f.attempt.ID)
	attemptLifecycleAssertCompleted(t, f, record)
	repeat, err := host.Start(context.Background(), req)
	if err != nil || !reflect.DeepEqual(record, repeat) {
		t.Fatal("terminal start did not return immutable history", repeat, err)
	}
	attemptE2EAssertAccounting(t, f, 9)
}

func TestPreparedAttemptLifecycleObserverCancellationDoesNotCancelAcceptedWork(t *testing.T) {
	f := newAttemptE2EFixtureWithOptions(t, attemptE2EOptions{reserveOnly: true})
	host := attemptLifecycleHost(t, f, f.service)
	started, release := attemptLifecycleGateFirstResponse(f)
	defer release()
	observer, cancel := context.WithCancel(context.Background())
	defer cancel()
	record, err := host.Start(observer, autopilot.StartAttemptRequest{TaskID: f.task, AttemptID: f.attempt.ID})
	if err != nil || record == nil {
		t.Fatal("reserved work was not accepted", record, err)
	}
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("accepted lifecycle did not reach response work")
	}
	cancel()
	release()
	attemptLifecycleAssertCompleted(t, f, attemptLifecycleWait(t, f.service, f.task, f.attempt.ID))
}

func TestPreparedAttemptLifecycleLostClaimAcknowledgementDoesNotRotateOrRepeat(t *testing.T) {
	f := newAttemptE2EFixtureWithOptions(t, attemptE2EOptions{reserveOnly: true})
	host := attemptLifecycleHost(t, f, f.service)
	f.base.store.loseNextClaim.Store(true)
	if _, err := host.Start(context.Background(), autopilot.StartAttemptRequest{TaskID: f.task, AttemptID: f.attempt.ID}); err != nil {
		t.Fatal(err)
	}
	record := attemptLifecycleWait(t, f.service, f.task, f.attempt.ID)
	if f.base.store.loseNextClaim.Load() {
		t.Fatal("claim acknowledgement fault was not reached")
	}
	attemptLifecycleAssertCompleted(t, f, record)
	view, err := f.store.Get(context.Background(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	claims := 0
	for _, event := range view.Document.Events {
		if event.Kind == "reproduction_claimed" && event.EntityID == f.attempt.ID {
			claims++
		}
	}
	if claims != 1 {
		t.Fatal("lost acknowledgement rotated the durable claim", claims)
	}
}

func TestPreparedAttemptLifecycleOrphanClaimIsReconciledWithoutHTTP(t *testing.T) {
	for _, spent := range []bool{false, true} {
		t.Run(map[bool]string{false: "unbound", true: "previously_spent"}[spent], func(t *testing.T) {
			f := newAttemptE2EFixture(t)
			wantSends := int64(0)
			if spent {
				if _, err := f.runWithoutSettlement(context.Background(), f.attempt.ClaimID); err != nil {
					t.Fatal(err)
				}
				wantSends = 9
			}
			host := attemptLifecycleHost(t, f, f.service)
			_, err := host.Start(context.Background(), autopilot.StartAttemptRequest{TaskID: f.task, AttemptID: f.attempt.ID})
			if err != nil && !errors.Is(err, contract.ErrInterrupted) {
				t.Fatal("orphan reconciliation failed", err)
			}
			record := attemptLifecycleWait(t, f.service, f.task, f.attempt.ID)
			if record.State != contract.AttemptInterrupted || record.Result.Verdict != "unknown" || record.Result.CompletionReason != "process_interrupted" || record.Result.CompletedRuns != 0 {
				t.Fatal("orphan claim was adopted as permission to execute", record)
			}
			attemptSettlementAssertTerminal(t, f, contract.AttemptInterrupted, "unknown", "PROCESS_INTERRUPTED")
			attemptE2EAssertAccounting(t, f, wantSends)
		})
	}
}

func TestPreparedAttemptLifecycleUnavailableInputIsUnknownFailureWithoutHTTP(t *testing.T) {
	f := newAttemptE2EFixtureWithOptions(t, attemptE2EOptions{reserveOnly: true})
	host := attemptLifecycleHost(t, f, f.service)
	if err := os.Remove(f.artifactPath); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Start(context.Background(), autopilot.StartAttemptRequest{TaskID: f.task, AttemptID: f.attempt.ID}); err != nil {
		t.Fatal(err)
	}
	record := attemptLifecycleWait(t, f.service, f.task, f.attempt.ID)
	if record.State != contract.AttemptFailed || record.Result.Verdict != "unknown" || record.Result.CompletionReason != "failed" || record.Result.CompletedRuns != 0 || record.Owner != f.attempt.Owner || record.Source != f.source || !canonicalReconID(record.ClaimID) || !contract.ValidAttemptResult(record.State, record.Runs, record.Result) {
		t.Fatal("unavailable input manufactured observations or lost source identity", record)
	}
	attemptE2EAssertAccounting(t, f, 0)
}

func TestPreparedAttemptLifecycleReconciliationSavesRetainedFactsWithoutHTTP(t *testing.T) {
	for _, lostAcknowledgement := range []bool{false, true} {
		t.Run(map[bool]string{false: "storage_restored", true: "lost_reconciliation_acknowledgement"}[lostAcknowledgement], func(t *testing.T) {
			f := newAttemptE2EFixture(t)
			f.base.store.failTerminal.Store(true)
			if record, err := f.executePrepared(context.Background(), f.attempt.ClaimID); record != nil || !errors.Is(err, contract.ErrInterrupted) {
				t.Fatal("unconfirmed save did not retain the original claim", record, err)
			}
			attemptE2EAssertUnsettledIdentity(t, f)
			attemptE2EAssertAccounting(t, f, 9)
			f.base.store.failTerminal.Store(false)
			f.base.store.loseNextTerminal.Store(lostAcknowledgement)
			req := autopilot.ExecuteAttemptRequest{TaskID: f.task, AttemptID: f.attempt.ID, ClaimID: f.attempt.ClaimID}
			record, err := f.service.ReconcileReproductionAttempt(context.Background(), req)
			if err != nil || record == nil || record.Result.CompletedRuns != 3 || record.Result.MatchedRuns != 3 || record.Result.HealthyControls != 6 || len(record.Result.Samples) != 9 {
				t.Fatal("metadata reconciliation lost the retained factual result", record, err)
			}
			saved := attemptSettlementAssertTerminal(t, f, contract.AttemptCompleted, "reproduced", "")
			if !reflect.DeepEqual(record, saved) || f.base.store.loseNextTerminal.Load() {
				t.Fatal("reconciliation did not confirm the original terminal payload", record, saved)
			}
			again, err := f.service.ReconcileReproductionAttempt(context.Background(), req)
			if err != nil || !reflect.DeepEqual(saved, again) {
				t.Fatal("repeated reconciliation changed terminal history", again, err)
			}
			if _, err := f.service.TaskContext(context.Background(), f.task); !errors.Is(err, contract.ErrInterrupted) {
				t.Fatal("one reconciled result cleared the task-wide uncertainty fence", err)
			}
			attemptE2EAssertAccounting(t, f, 9)
		})
	}
}

func TestPreparedAttemptLifecycleStartupRecoveryNeverReplaysRetainedWork(t *testing.T) {
	for _, mode := range []string{"reserved", "claimed", "uncertain", "completed"} {
		t.Run(mode, func(t *testing.T) {
			f := newAttemptE2EFixtureWithOptions(t, attemptE2EOptions{reserveOnly: mode == "reserved"})
			wantSends := int64(0)
			var completed *contract.ReproductionAttempt
			if mode == "uncertain" || mode == "completed" {
				f.base.store.failTerminal.Store(mode == "uncertain")
				var err error
				completed, err = f.executePrepared(context.Background(), f.attempt.ClaimID)
				if mode == "uncertain" && !errors.Is(err, contract.ErrInterrupted) || mode == "completed" && err != nil {
					t.Fatal("fixture did not establish the selected persistence state", completed, err)
				}
				f.base.store.failTerminal.Store(false)
				wantSends = 9
			}
			if err := f.service.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			recovered, err := autopilot.New(f.base.store, func(context.Context) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := recovered.Close(context.Background()); err != nil {
					t.Error(err)
				}
			}()
			if err := recovered.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			record, err := f.store.GetAttempt(context.Background(), f.task, f.attempt.ID)
			if err != nil || record == nil || record.Owner != f.attempt.Owner || record.Source != f.source || record.ClaimID != f.attempt.ClaimID || record.Epoch != f.attempt.Epoch || !record.StartedAt.Equal(f.attempt.StartedAt) {
				t.Fatal("recovery changed immutable attempt ownership", record, err)
			}
			if mode == "completed" {
				if !reflect.DeepEqual(completed, record) {
					t.Fatal("recovery changed committed factual history", completed, record)
				}
			} else if record.State != contract.AttemptInterrupted || record.Result.Verdict != "unknown" || record.Result.CompletionReason != "process_interrupted" || record.Result.CompletedRuns != 0 {
				t.Fatal("recovery manufactured a verdict for unresolved work", record)
			}
			if err := recovered.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			again, err := f.store.GetAttempt(context.Background(), f.task, f.attempt.ID)
			if err != nil || !reflect.DeepEqual(record, again) {
				t.Fatal("repeated recovery rewrote attempt history", again, err)
			}
			attemptE2EAssertAccounting(t, f, wantSends)
		})
	}
}

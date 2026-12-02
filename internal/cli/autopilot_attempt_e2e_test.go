package cli

import (
	"bytes"
	"context"
	"encoding/json"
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
	"ffuuzz/internal/model"
)

func attemptE2EAssertAccounting(t *testing.T, f *attemptE2EFixture, sends int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	budget, err := f.store.GetBudget(ctx, f.task)
	if err != nil || budget.Usage.TargetAttempts != sends || budget.Outstanding != 0 || budget.Usage.ModelCalls != 0 || f.sends.Load() != sends {
		t.Fatal("physical sends and durable accounting disagree", budget, f.sends.Load(), err)
	}
}

func attemptE2EAssertUnsettledIdentity(t *testing.T, f *attemptE2EFixture) *contract.ReproductionAttempt {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	record, err := f.store.GetAttempt(ctx, f.task, f.attempt.ID)
	if err != nil || record == nil || record.State != contract.AttemptRunning || record.Owner != f.attempt.Owner || record.ClaimID != f.attempt.ClaimID || record.Source != f.source || !reflect.DeepEqual(record.Result, f.attempt.Result) || !record.FinishedAt.IsZero() {
		t.Fatal("execution changed immutable identity or invented terminal history", record, err)
	}
	var manual int
	if err := f.base.database.DB.GetContext(ctx, &manual, `SELECT count(*) FROM findings WHERE id=$1 AND (COALESCE(reproduce_status,'')<>'' OR reproduce_attempt_id IS NOT NULL OR reproduce_result IS NOT NULL)`, f.source.FindingID); err != nil || manual != 0 {
		t.Fatal("task execution changed the manual reproduction projection", manual, err)
	}
	return record
}

func TestPreparedAttemptE2ESealedSourceSurvivesReplacementAndDeletion(t *testing.T) {
	for _, change := range []string{"replace", "delete"} {
		t.Run(change, func(t *testing.T) {
			f := newAttemptE2EFixture(t)
			if f.source.ArtifactRunID == f.source.OccurrenceRunID || f.input.Metadata().Artifact.ArtifactRunID != f.source.ArtifactRunID {
				t.Fatal("historical provenance was replaced by the selected occurrence")
			}
			snapshotBefore, err := f.service.GetSnapshot(context.Background(), f.task, f.source.SnapshotID)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "replace":
				changed := bytes.ReplaceAll(f.raw, []byte(`"trigger"`), []byte(`"changed"`))
				if bytes.Equal(changed, f.raw) || len(changed) != len(f.raw) {
					t.Fatal("fixture must replace content while retaining its size")
				}
				if err := os.WriteFile(f.artifactPath, changed, 0600); err != nil {
					t.Fatal(err)
				}
			case "delete":
				if err := os.Remove(f.artifactPath); err != nil {
					t.Fatal(err)
				}
			}
			preparer, err := newAttemptArtifactPreparer(f.service, f.ops.FindingService)
			if err != nil {
				t.Fatal(err)
			}
			if input, err := preparer.Prepare(context.Background(), f.task, f.attempt.ID); input != nil || !errors.Is(err, contract.ErrExecutionInputsUnavailable) {
				t.Fatal("fresh preparation substituted a changed source", input, err)
			}
			findingReads, receiptReads := f.findings.reads, f.receipts.reads
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			result, err := f.runWithoutSettlement(ctx, f.attempt.ClaimID)
			if err != nil || result.Verdict != "confirmed" || result.Runs != 3 || result.CompletedRuns != 3 || result.MatchedRuns != 3 || result.HealthyControls != 6 || len(result.Samples) != 9 {
				t.Fatal("sealed input did not reach the existing controlled evaluator", result, err)
			}
			if f.findings.reads != findingReads || f.receipts.reads != receiptReads {
				t.Fatal("execution resolved source storage again")
			}
			encoded, err := json.Marshal(result)
			if err != nil || bytes.Contains(encoded, []byte("PRIVATE")) || bytes.Contains(encoded, []byte("fixture.invalid")) || bytes.Contains(encoded, []byte("/fixture")) {
				t.Fatal("private inputs escaped the measured result", err)
			}
			snapshotAfter, err := f.service.GetSnapshot(ctx, f.task, f.source.SnapshotID)
			if err != nil || !reflect.DeepEqual(snapshotBefore, snapshotAfter) {
				t.Fatal("execution refreshed immutable evidence", err)
			}
			attemptE2EAssertAccounting(t, f, 9)
			attemptE2EAssertUnsettledIdentity(t, f)
		})
	}
}

type attemptE2EGatedReader struct {
	ctx     context.Context
	reader  io.Reader
	started chan struct{}
	resume  chan struct{}
	once    sync.Once
}

func (r *attemptE2EGatedReader) Read(p []byte) (int, error) {
	r.once.Do(func() { close(r.started) })
	select {
	case <-r.resume:
		return r.reader.Read(p)
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	}
}

func TestPreparedAttemptE2EObserverCancellationDoesNotCancelAcceptedWork(t *testing.T) {
	f := newAttemptE2EFixture(t)
	started, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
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
	observer, cancel := context.WithCancel(context.Background())
	defer cancel()
	type outcome struct {
		result model.ReproductionResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := f.runWithoutSettlement(observer, f.attempt.ClaimID)
		done <- outcome{result, err}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("execution did not enter the first owned response")
	}
	cancel()
	select {
	case got := <-done:
		t.Fatal("observer cancellation ended accepted execution", got.err)
	default:
	}
	release()
	select {
	case got := <-done:
		if got.err != nil || got.result.Verdict != "confirmed" || got.result.CompletedRuns != 3 {
			t.Fatal("accepted execution inherited observer cancellation", got.result, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("accepted execution did not finish after response release")
	}
	attemptE2EAssertAccounting(t, f, 9)
	attemptE2EAssertUnsettledIdentity(t, f)
}

type attemptE2EBlockingBody struct {
	ctx       context.Context
	started   chan struct{}
	cancelled chan struct{}
	allowExit chan struct{}
	closed    chan struct{}
	readOnce  sync.Once
	closeOnce sync.Once
}

func (b *attemptE2EBlockingBody) Read([]byte) (int, error) {
	b.readOnce.Do(func() { close(b.started) })
	<-b.ctx.Done()
	close(b.cancelled)
	<-b.allowExit
	return 0, b.ctx.Err()
}

func (b *attemptE2EBlockingBody) Close() error {
	b.closeOnce.Do(func() { close(b.closed) })
	return nil
}

func TestPreparedAttemptE2ECancelStopAndShutdownDrainResponseWork(t *testing.T) {
	for _, mode := range []string{"attempt_cancel", "task_stop", "engine_shutdown", "operations_shutdown", "task_shutdown"} {
		t.Run(mode, func(t *testing.T) {
			f := newAttemptE2EFixture(t)
			body := &attemptE2EBlockingBody{started: make(chan struct{}), cancelled: make(chan struct{}), allowExit: make(chan struct{}), closed: make(chan struct{})}
			release := sync.OnceFunc(func() { close(body.allowExit) })
			defer release()
			f.transport = func(request *http.Request) (*http.Response, error) {
				body.ctx = request.Context()
				response := attemptE2EResponse(request, http.StatusOK)
				response.Body = body
				return response, nil
			}
			done := make(chan error, 1)
			go func() {
				result, err := f.runWithoutSettlement(context.Background(), f.attempt.ClaimID)
				if result.Verdict != "" {
					err = errors.New("cancelled execution exposed an observation")
				}
				done <- err
			}()
			select {
			case <-body.started:
			case <-time.After(5 * time.Second):
				t.Fatal("execution did not enter response work")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			switch mode {
			case "attempt_cancel":
				if _, err := f.service.CancelReproductionAttempt(ctx, autopilot.AttemptRequest{Command: f.base.command(t, "e2e-cancel"), AttemptID: f.attempt.ID}); err != nil {
					t.Fatal(err)
				}
			case "task_stop":
				stopped, err := f.service.Stop(ctx, f.base.command(t, "e2e-stop"))
				if err != nil || !stopped.Accepted {
					t.Fatal("Stop was not accepted", stopped, err)
				}
			}
			if mode == "attempt_cancel" || mode == "task_stop" {
				// Prove this command cancelled the actual HTTP read before a
				// later Close could hide a broken Cancel/Stop implementation.
				select {
				case <-body.cancelled:
				case <-ctx.Done():
					t.Fatal("accepted command did not cancel response reading")
				}
			}
			shutdown := make(chan error, 1)
			go func() {
				switch mode {
				case "engine_shutdown":
					shutdown <- f.engine.StopAll(ctx)
				case "operations_shutdown":
					shutdown <- f.ops.Close(ctx)
				default:
					shutdown <- f.service.Close(ctx)
				}
			}()
			select {
			case <-body.cancelled:
			case <-ctx.Done():
				t.Fatal("cancellation did not reach response reading")
			}
			select {
			case err := <-shutdown:
				t.Fatal("shutdown returned before response work exited", err)
			default:
			}
			record := attemptE2EAssertUnsettledIdentity(t, f)
			if (mode == "attempt_cancel" || mode == "task_stop") && !record.CancelRequested {
				t.Fatal("accepted cancellation was not recorded")
			}
			release()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) && !errors.Is(err, contract.ErrStopped) {
					t.Fatal("interrupted execution lost its cancellation", err)
				}
			case <-ctx.Done():
				t.Fatal("execution did not exit after response release")
			}
			select {
			case err := <-shutdown:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("shutdown did not drain the owned execution")
			}
			select {
			case <-body.closed:
			default:
				t.Fatal("response body was not closed")
			}
			attemptE2EAssertAccounting(t, f, 1)
			attemptE2EAssertUnsettledIdentity(t, f)
		})
	}
}

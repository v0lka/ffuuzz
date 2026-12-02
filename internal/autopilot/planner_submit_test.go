package autopilot

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	spark "github.com/v0lka/sp4rk/llm"
)

func TestPlannerSubmitReturnsDurableAcceptanceBeforeModelFinishes(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	f, planner, _, _ := plannerRuntimeFixture(t, factoryCaller(func(ctx context.Context, _ spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		close(entered)
		select {
		case <-release:
			return plannerFinish(t, "Done once"), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}))
	observer, cancel := context.WithCancel(context.Background())
	request := PlannerRequest{TaskID: f.id, Key: "asynchronous"}
	accepted, err := planner.Submit(observer, request)
	if err != nil || accepted.Status != "running" || accepted.TurnID == "" {
		t.Fatal(accepted, err)
	}
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil || view.Document.PlannerTurns[accepted.TurnID].Status != "running" {
		t.Fatal(view, err)
	}
	cancel()
	<-entered
	duplicate, err := planner.Submit(context.Background(), request)
	if err != nil || duplicate.TurnID != accepted.TurnID || calls.Load() != 1 {
		t.Fatal(duplicate, err, calls.Load())
	}
	close(release)
	finished, err := planner.Run(context.Background(), request)
	if err != nil || finished.Status != "completed" || finished.TurnID != accepted.TurnID {
		t.Fatal(finished, err)
	}
	duplicate, err = planner.Submit(context.Background(), request)
	if err != nil || duplicate.Status != "completed" || calls.Load() != 1 {
		t.Fatal(duplicate, err, calls.Load())
	}
}

func TestPlannerSubmitCancellationDuringAcceptanceDoesNotCancelOwnedWork(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	f, planner, _, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		return plannerFinish(t, "Durably accepted"), nil
	}))
	var once sync.Once
	f.store.saveHook = func(ctx context.Context) error {
		once.Do(func() { close(entered); <-release })
		return ctx.Err()
	}
	observer, cancel := context.WithCancel(context.Background())
	request := PlannerRequest{TaskID: f.id, Key: "acceptance-observer-cancelled"}
	result := make(chan error, 1)
	go func() { _, err := planner.Submit(observer, request); result <- err }()
	<-entered
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	close(release)
	ctx, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	finished, err := planner.Run(ctx, request)
	if err != nil || finished.Status != "completed" {
		t.Fatal(finished, err)
	}
}

func TestPlannerSubmitRejectsFailedAcceptanceBeforeModel(t *testing.T) {
	var calls atomic.Int32
	f, planner, _, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		return plannerFinish(t, "Never reached"), nil
	}))
	f.store.saveHook = func(context.Context) error { return contract.ErrLimit }
	if _, err := planner.Submit(context.Background(), PlannerRequest{TaskID: f.id, Key: "refused"}); !errors.Is(err, contract.ErrLimit) || calls.Load() != 0 {
		t.Fatal(err, calls.Load())
	}
}

func TestPlannerSubmitConfirmsLostAcceptanceAcknowledgementByExactClaim(t *testing.T) {
	var calls atomic.Int32
	f, planner, _, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		return plannerFinish(t, "Once after lost acknowledgement"), nil
	}))
	f.service.store = &workspaceAckStore{memoryStore: f.store, lose: true}
	request := PlannerRequest{TaskID: f.id, Key: "lost-acceptance-ack"}
	accepted, err := planner.Submit(context.Background(), request)
	if err != nil || accepted.TurnID == "" || accepted.Status != "running" {
		t.Fatal(accepted, err)
	}
	finished, err := planner.Run(context.Background(), request)
	if err != nil || finished.TurnID != accepted.TurnID || finished.Status != "completed" || calls.Load() != 1 {
		t.Fatal(finished, err, calls.Load())
	}
}

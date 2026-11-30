package engine

import (
	"context"
	"math/rand"
	"testing"

	"github.com/rs/zerolog"

	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/model"
)

// Scheduling preserves the random stream and explicit zero sequence share after extraction.
func TestRunSchedulerPreservesTaskSeedsAndMode(t *testing.T) {
	seeds := []model.RecordingSession{{ID: "seed", Entries: []model.Exchange{{
		Request: model.RequestData{Method: "GET", Path: "/items"},
	}}}}
	for _, tc := range []struct {
		name    string
		share   float64
		session bool
		want    []int64
	}{
		{"targeted", 0, false, []int64{3440579354231278675, 608747136543856411, 5571782338101878760}},
		{"session", 1, true, []int64{3440579354231278675, 5571782338101878760, 404153945743547657}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			planner, err := NewEndpointPlanner(seeds, nil, 0, 42)
			if err != nil {
				t.Fatal(err)
			}
			tracker := &executionTracker{}
			scheduler := runScheduler{limits: model.CampaignLimits{MaxTests: 3, SequenceShare: tc.share},
				seeds: seeds, rng: rand.New(rand.NewSource(42)), planner: planner,
				feedback: NewSeedInterestTracker(), execution: tracker, logger: zerolog.Nop()}
			queue := newTaskQueue(1, 3)
			if generated := scheduler.generate(context.Background(), queue, 1); generated != 3 {
				t.Fatalf("admitted %d tasks, want 3", generated)
			}
			for i, seed := range tc.want {
				task, ok := queue.Pop(context.Background(), 0)
				if !ok || task.MutationSeed != seed || task.SessionMode != tc.session || task.Session.ID != "seed" {
					t.Fatalf("task %d changed: %+v, want seed %d, session %v", i, task, seed, tc.session)
				}
				if !tc.session && task.TargetEndpoint != endpoint.NewKey("GET", "/items") {
					t.Fatal("target attribution lost", task.TargetEndpoint)
				}
			}
			if _, ok := queue.Pop(context.Background(), 0); ok || tracker.snapshot().TasksGenerated != 3 {
				t.Fatal("scheduler did not close at the configured limit")
			}
		})
	}
}

// Cancellation closes admission without generating a fallback request.
func TestRunSchedulerCanceledBeforeAdmission(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tracker := &executionTracker{}
	scheduler := runScheduler{execution: tracker, logger: zerolog.Nop()}
	queue := newTaskQueue(1, 1)
	if scheduler.generate(ctx, queue, 1) != 0 || tracker.snapshot().TasksGenerated != 0 {
		t.Fatal("canceled run generated a task")
	}
	if _, ok := queue.Pop(context.Background(), 0); ok {
		t.Fatal("canceled generator left its queue open")
	}
}

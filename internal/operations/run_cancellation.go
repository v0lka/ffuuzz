package operations

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/jobruntime"
)

// Persistence owns reservations; runtime adapters only deliver idempotent notifications.
type RunControls interface {
	Request(context.Context, string, string, string) (*model.RunControl, error)
	Get(context.Context, string) (*model.RunControl, error)
	ForRun(context.Context, string, string, string) (*model.RunControl, error)
	Pending(context.Context) ([]model.RunControl, error)
}
type RunStopInput struct {
	Kind       string `json:"kind"`
	ResourceID string `json:"resource_id"`
	RunID      string `json:"run_id"`
}

func (s *coordinator) RunStopEnabled() bool { return s.runControls != nil }

// A stop receipt confirms a durable intent, independently of terminal run persistence.
func stopReceipt(r *model.RunControl) *Operation {
	kind := map[string]string{"http": "stop_campaign", "grpc": "stop_grpc_campaign", "crawl": "stop_crawl"}[r.Kind]
	data, _ := json.Marshal(r)
	return &Operation{ID: r.ID, Kind: kind, ResourceID: r.ResourceID, RunID: r.RunID, Status: "COMPLETED", CreatedAt: r.CreatedAt, UpdatedAt: r.CreatedAt, Result: data}
}
func (s *coordinator) RequestRunStop(ctx context.Context, in RunStopInput) (*Operation, error) {
	if s.runControls == nil {
		return nil, Fail("UNAVAILABLE", "run cancellation is unavailable", KindUnavailable)
	}
	if in.Kind != "http" && in.Kind != "grpc" && in.Kind != "crawl" {
		return nil, Fail("INVALID_KIND", "invalid run kind", KindInvalid)
	}
	resource, err := NormalizeID(in.ResourceID)
	if err != nil {
		return nil, err
	}
	run, err := NormalizeID(in.RunID)
	if err != nil {
		return nil, err
	}
	ctx, finish, err := s.Tasks.Begin(ctx, "run_stop", 16, 5*time.Second)
	if err != nil {
		return nil, jobruntime.TaskError(err, Fail("UNAVAILABLE", "service is shutting down", KindUnavailable), Fail("BUSY", "cancellation capacity reached", KindBusy))
	}
	defer finish()
	r, err := s.runControls.Request(ctx, in.Kind, resource, run)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, Fail("NOT_FOUND", "run not found", KindNotFound)
	}
	if r.Requested && !r.Closed {
		s.deliverRunStop(*r)
	}
	return stopReceipt(r), nil
}

// Reconcile notifications only: never repeat target traffic after an uncertain write.
func (s *coordinator) reconcileRunStops(ctx context.Context) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			read, cancel := context.WithTimeout(ctx, 2*time.Second)
			rows, err := s.runControls.Pending(read)
			cancel()
			if err != nil {
				if ctx.Err() == nil && s.onBackgroundError != nil {
					s.onBackgroundError(fmt.Errorf("read pending run stops: %w", err))
				}
				continue
			}
			for _, r := range rows {
				s.deliverRunStop(r)
			}
		}
	}
}

// One identity cancels queued preparation and an already admitted engine run.
func (s *coordinator) deliverRunStop(r model.RunControl) {
	if r.Kind == "http" {
		s.Tasks.CancelTask("operation", r.RunID)
	}
	if s.cancelRun != nil {
		s.cancelRun(r)
	}
}

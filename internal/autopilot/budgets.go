package autopilot

import (
	"context"
	"errors"
	"sync"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

type ModelRequest struct {
	TaskID, BackendID         string
	InputTokens, OutputTokens int64
}

type ModelUsage struct {
	InputTokens, OutputTokens int64
	Attempted, Estimated      bool
}

type ModelLease struct {
	ctx    context.Context
	settle func(ModelUsage) error
}

func (l *ModelLease) Context() context.Context        { return l.ctx }
func (l *ModelLease) Complete(usage ModelUsage) error { return l.settle(usage) }

// AdmitModel owns the process inference slot until Complete. Queue time counts
// toward a started task's deadline; provider timeout starts after this returns.
func (s *TaskService) AdmitModel(ctx context.Context, req ModelRequest) (*ModelLease, error) {
	ctx, finish, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	failed := true
	defer func() {
		if failed {
			finish()
		}
	}()
	if s.budgets == nil || !validID(req.TaskID) || req.InputTokens < 0 || req.OutputTokens <= 0 {
		return nil, public(contract.ErrInvalid)
	}
	root, err := s.TaskContext(ctx, req.TaskID)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(root, cancel)
	cleanup := func() { stop(); cancel(); finish() }
	select {
	case s.inference <- struct{}{}:
	case <-ctx.Done():
		stop()
		cancel()
		return nil, public(ctx.Err())
	}
	release := func() { <-s.inference; cleanup() }
	// Attempt claim/settlement can advance the task between this read and SQL
	// admission. Retry only a confirmed conflict, before any inference, with the
	// same permit identity. Unknown outcomes and non-fresh receipts stay closed.
	id := uuid.NewString()
	var p contract.BudgetPermit
	for retry := 0; retry < 5; retry++ {
		var v *contract.View
		v, err = s.Get(ctx, req.TaskID)
		if err != nil {
			break
		}
		if v.Document.ReportSeal != nil {
			err = contract.ErrConflict
			break
		}
		if err = s.check(ctx); err != nil {
			break
		}
		p, err = s.budgets.ReserveBudget(ctx, contract.BudgetRequest{ID: id, TaskID: req.TaskID, TaskRevision: v.Document.Task.Revision, Epoch: s.epoch, Kind: "model", BackendID: req.BackendID, PolicyRef: v.Document.Task.ApprovedConstraintsRef, InputTokens: req.InputTokens, OutputTokens: req.OutputTokens})
		if !errors.Is(err, contract.ErrConflict) {
			break
		}
	}
	if err != nil || !p.Fresh {
		if errors.Is(err, contract.ErrBudget) {
			s.cancelTask(req.TaskID)
		}
		<-s.inference
		stop()
		cancel()
		if err == nil {
			err = contract.ErrConflict
		}
		return nil, public(err)
	}
	var once sync.Once
	var result error
	lease := &ModelLease{ctx: ctx}
	lease.settle = func(u ModelUsage) error {
		once.Do(func() {
			defer release()
			result = s.settleBudget(contract.BudgetSettlement{ID: p.ID, TaskID: req.TaskID, Epoch: s.epoch, Attempted: u.Attempted, Estimated: u.Estimated, InputTokens: u.InputTokens, OutputTokens: u.OutputTokens})
		})
		return result
	}
	failed = false
	return lease, nil
}

// Settlement has prepaid storage and survives Stop/BeginShutdown cancellation.
// A failed settlement leaves the reservation charged, never authorizes replay.
func (s *TaskService) settleBudget(req contract.BudgetSettlement) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := s.budgets.SettleBudget(ctx, req)
	if err == nil {
		if budget, readErr := s.budgets.GetBudget(ctx, req.TaskID); readErr == nil && budget.Exhausted {
			s.retireTask(req.TaskID)
		}
	}
	return public(err)
}

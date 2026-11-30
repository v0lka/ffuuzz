package autopilot

import (
	"context"
	"strings"
	"sync"
	"time"

	"ffuuzz/internal/autopilot/contract"
)

// This binding owns cancellation and admission only. It installs no runner and
// never changes the attempt's durable execution state on release.
type attemptTrafficBinding struct {
	cancel   context.CancelFunc
	active   bool // guarded by service.mu; spent claims remain fenced
	terminal bool // only an observed durable terminal record releases a tombstone
}

// BindReproductionTraffic is a trusted application capability, never a role
// tool. The caller must already hold the exact durable claim. Release is required
// after all request/body work exits; it does not settle the attempt journal.
// The returned context belongs to the service, independently of the observer.
func (s *TaskService) BindReproductionTraffic(ctx context.Context, taskID, attemptID, claimID string, credentialRefs []string) (context.Context, func(), error) {
	work, finish, err := s.begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer finish()
	if !validID(attemptID) || !validID(claimID) || s.attempts == nil || s.budgets == nil {
		return nil, nil, public(contract.ErrInvalid)
	}
	view, err := s.Get(work, taskID)
	if err != nil {
		return nil, nil, err
	}
	record, err := s.attempts.GetAttempt(work, taskID, attemptID)
	if err != nil {
		return nil, nil, public(err)
	}
	if record == nil {
		return nil, nil, public(contract.ErrPermission)
	}
	resourceID := ""
	for id, resource := range view.Document.Resources {
		if resource.Kind == "reproduction" && resource.ResourceID == attemptID && resource.ActionID == record.Owner.ActionID {
			if resourceID != "" {
				return nil, nil, public(contract.ErrPermission)
			}
			resourceID = id
		}
	}
	if _, err := s.boundTrafficPolicy(work, &view.Document, resourceID, claimID); err != nil {
		return nil, nil, public(err)
	}
	root, err := s.TaskContext(work, taskID)
	if err != nil {
		return nil, nil, err
	}
	key := taskID + "/" + attemptID
	s.mu.Lock()
	if run := s.attemptRuns[key]; run != nil && ctx.Value(attemptLifecycleKey{}) != run {
		s.mu.Unlock()
		return nil, nil, public(contract.ErrConflict)
	}
	if s.closed || root.Err() != nil {
		s.mu.Unlock()
		return nil, nil, public(contract.ErrStopped)
	}
	if s.attemptTraffic == nil {
		s.attemptTraffic = map[string]*attemptTrafficBinding{}
	}
	if s.attemptTraffic[key] != nil {
		s.mu.Unlock()
		return nil, nil, public(contract.ErrConflict)
	}
	if len(s.attemptTraffic) >= 4096 {
		s.mu.Unlock()
		return nil, nil, public(contract.ErrLimit)
	}
	bound, cancel := context.WithCancel(root)
	binding := &attemptTrafficBinding{cancel: cancel, active: true}
	s.attemptTraffic[key] = binding
	s.wg.Add(1)
	s.mu.Unlock()
	release := sync.OnceFunc(func() {
		cancel()
		s.mu.Lock()
		binding.active = false
		if binding.terminal {
			delete(s.attemptTraffic, key)
		}
		s.mu.Unlock()
		s.wg.Done()
	})
	// Re-read after registration: a concurrent committed cancellation must either
	// see this binding or be observed here. A failed read also denies the binding.
	guarded, err := s.bindTraffic(bound, taskID, resourceID, claimID, credentialRefs, bound)
	if err == nil && bound.Err() != nil {
		err = contract.ErrStopped
	}
	if err != nil {
		release()
		s.syncAttemptTraffic(work, taskID, attemptID, nil)
		return nil, nil, public(err)
	}
	return guarded, release, nil
}

// boundTrafficPolicy validates ownership from one task view. Storage repeats
// the exact ledger checks under the budget transaction's task/control locks.
func (s *TaskService) boundTrafficPolicy(ctx context.Context, doc *contract.Document, resourceID, claimID string) (string, error) {
	if claimID == "" {
		return trafficPolicy(doc, resourceID)
	}
	resource, ok := doc.Resources[resourceID]
	if !ok || resource.ID != resourceID || resource.Kind != "reproduction" || resource.Status != "active" || s.attempts == nil {
		return "", contract.ErrPermission
	}
	record, err := s.attempts.GetAttempt(ctx, doc.Task.ID, resource.ResourceID)
	if err != nil {
		return "", err
	}
	if !attemptOwned(doc, record) || record.State != contract.AttemptRunning || record.ClaimID != claimID || record.Epoch != s.epoch || record.Epoch != doc.Task.Epoch || record.Owner.PlanVersion != doc.Task.PlanVersion || resource.ActionID != record.Owner.ActionID || resource.RunID != record.Source.OccurrenceRunID {
		return "", contract.ErrPermission
	}
	if record.CancelRequested {
		return "", contract.ErrStopped
	}
	action := doc.Actions[record.Owner.ActionID]
	delegation := doc.Delegations[record.Owner.DelegationID]
	step := doc.Steps[record.Owner.StepID]
	if action.Status != "running" || delegation.Status != "running" || delegation.Epoch != s.epoch || delegation.Execution == nil || delegation.Execution.RoleID != "triage" || step.Status != "running" {
		return "", contract.ErrPermission
	}
	ref := delegationPolicy(doc, delegation)
	if ref == "" {
		return "", contract.ErrPermission
	}
	return ref, nil
}

func (s *TaskService) cancelAttemptTraffic(taskID, attemptID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run := s.attemptRuns[taskID+"/"+attemptID]; run != nil {
		run.cancel()
	}
	if binding := s.attemptTraffic[taskID+"/"+attemptID]; binding != nil {
		binding.cancel()
	}
}

// An authorized cancellation whose write acknowledgement is uncertain must
// also fence a binding registered before the commit becomes visible.
func (s *TaskService) requestAttemptTrafficCancel(taskID, attemptID string) {
	key := taskID + "/" + attemptID
	s.mu.Lock()
	if run := s.attemptRuns[key]; run != nil {
		run.cancel()
	}
	if s.attemptTraffic == nil {
		s.attemptTraffic = map[string]*attemptTrafficBinding{}
	}
	if binding := s.attemptTraffic[key]; binding != nil {
		binding.cancel()
		s.mu.Unlock()
		return
	}
	if len(s.attemptTraffic) < 4096 {
		s.attemptTraffic[key] = &attemptTrafficBinding{cancel: func() {}}
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	s.markTrafficUncertain(taskID)
}

func (s *TaskService) attemptTrafficActive(taskID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, run := range s.attemptRuns {
		if run.active && strings.HasPrefix(key, taskID+"/") {
			return true
		}
	}
	for key, binding := range s.attemptTraffic {
		if binding.active && strings.HasPrefix(key, taskID+"/") {
			return true
		}
	}
	return false
}

func (s *TaskService) markTrafficUncertain(taskID string) {
	s.mu.Lock()
	if s.trafficFaults == nil {
		s.trafficFaults = map[string]bool{}
	}
	s.trafficFaults[taskID] = true
	s.mu.Unlock()
	s.retireTask(taskID)
}

func (s *TaskService) trafficTaskUncertain(taskID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.trafficFaults[taskID]
}

// A lost acknowledgement may still have committed the cancellation. Observe it
// without the cancelled caller, bounded independently from request execution.
func (s *TaskService) syncAttemptTraffic(ctx context.Context, taskID, attemptID string, record *contract.ReproductionAttempt) {
	if record == nil {
		check, cancel := context.WithTimeout(context.WithoutCancel(ctx), 250*time.Millisecond)
		defer cancel()
		var err error
		record, err = s.attempts.GetAttempt(check, taskID, attemptID)
		if err != nil {
			// Uncertain cancellation acknowledgement cannot leave local I/O
			// running indefinitely. The ledger remains unresolved for settlement.
			s.cancelAttemptTraffic(taskID, attemptID)
			return
		}
	}
	if record != nil && (record.CancelRequested || record.State.Terminal()) {
		s.mu.Lock()
		key := taskID + "/" + attemptID
		if run := s.attemptRuns[key]; run != nil {
			run.cancel()
		}
		if binding := s.attemptTraffic[key]; binding != nil {
			binding.cancel()
			binding.terminal = binding.terminal || record.State.Terminal()
			if binding.terminal && !binding.active {
				delete(s.attemptTraffic, key)
			}
		}
		s.mu.Unlock()
	}
}

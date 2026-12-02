package autopilot

import (
	"context"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
)

// ApproveConstraints is a trusted user command. Never register it as an agent
// tool. A Planner proposal changes neither these permissions nor task limits.
type ApproveConstraintsRequest struct {
	Command
	ConstraintsRef string
	Limits         contract.Limits
}

func (s *TaskService) ApproveConstraints(ctx context.Context, req ApproveConstraintsRequest) (contract.Receipt, error) {
	deadlineChanged := false
	r, err := s.mutate(ctx, req.Command, "constraints_approved", struct {
		Ref    string
		Limits contract.Limits
	}{req.ConstraintsRef, req.Limits}, false, func(doc *contract.Document) (string, error) {
		if !validLimits(req.Limits) {
			return "", contract.ErrInvalid
		}
		if _, err := s.loadPolicy(ctx, doc.Task.ID, req.ConstraintsRef); err != nil {
			return "", err
		}
		if doc.Task.StartedAt.IsZero() {
			return "", contract.ErrConflict
		} // Initial approval is Start's exact plan confirmation.
		doc.Task.ApprovedConstraintsRef, doc.Task.Limits = req.ConstraintsRef, req.Limits
		if len(doc.ConstraintHistory) == 0 || doc.ConstraintHistory[len(doc.ConstraintHistory)-1] != req.ConstraintsRef {
			if len(doc.ConstraintHistory) >= contract.MaxSnapshots {
				return "", contract.ErrLimit
			}
			doc.ConstraintHistory = append(doc.ConstraintHistory, req.ConstraintsRef)
		}
		deadline := doc.Task.StartedAt.Add(time.Duration(req.Limits.DurationSeconds) * time.Second)
		deadlineChanged = !deadline.Equal(doc.Task.DeadlineAt)
		doc.Task.DeadlineAt = deadline
		return req.ConstraintsRef, nil
	})
	// A lost write acknowledgement or an old receipt does not describe current
	// authority. Refresh even after an error, without changing the command result.
	refresh, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if view, readErr := s.Get(refresh, req.TaskID); readErr == nil {
		task := view.Document.Task
		if view.StopRequested || task.State.Terminal() || task.Epoch != s.epoch {
			s.retireTask(req.TaskID)
			return r, err
		}
		s.mu.Lock()
		if !s.closed {
			// Fence TaskContext reads that began before this authority refresh.
			s.generation++
			if _, exists := s.tasks[req.TaskID]; exists {
				s.taskContextLocked(task)
			}
		}
		lane := s.lanes[req.TaskID]
		s.mu.Unlock()
		if lane != nil {
			lane.SetLimitsVersion(task.Revision, int(task.Limits.Concurrency), int(task.Limits.Rate))
		}
	} else if deadlineChanged {
		// Unreadable authority cannot justify keeping the pre-command deadline.
		// A newer root is already synchronized and must survive this older result.
		s.mu.Lock()
		s.generation++
		if root, exists := s.tasks[req.TaskID]; exists && root.revision <= req.ExpectedRevision {
			root.cancel()
			delete(s.tasks, req.TaskID)
		}
		s.mu.Unlock()
	}
	return r, err
}

func (s *TaskService) loadPolicy(ctx context.Context, taskID, ref string) (*policy.Policy, error) {
	snapshot, err := s.requireSnapshot(ctx, taskID, ref, "constraints")
	if err != nil {
		return nil, err
	}
	p, err := policy.Parse(snapshot.Content)
	if err != nil {
		return nil, contract.ErrInvalid
	}
	return p, nil
}

// AuthorizeTool checks host-known role authority under both the immutable
// delegation plan and current user approval. No model-supplied scope is trusted.
func (s *TaskService) AuthorizeTool(ctx context.Context, taskID, delegationID, tool string) error {
	if s.budgets != nil {
		budget, err := s.budgets.GetBudget(ctx, taskID)
		if err != nil {
			return public(err)
		}
		if budget.Exhausted {
			return public(contract.ErrBudget)
		}
	}
	v, err := s.Get(ctx, taskID)
	if err != nil {
		return err
	}
	d := &v.Document
	delegation, ok := d.Delegations[delegationID]
	if !ok || delegation.Epoch != s.epoch || delegation.Status != "running" || v.StopRequested || d.Task.State != contract.Running && d.Task.State != contract.WaitingUser || !d.Task.DeadlineAt.After(time.Now()) {
		return public(contract.ErrPermission)
	}
	if d.Task.State == contract.WaitingUser && !waitingReadTool(tool) {
		return public(contract.ErrPermission)
	}
	ref := delegationPolicy(d, delegation)
	frozen, err := s.loadPolicy(ctx, taskID, ref)
	if err != nil {
		return public(err)
	}
	// Identical immutable references need one read within this authorization only.
	current := frozen
	if d.Task.ApprovedConstraintsRef != ref {
		current, err = s.loadPolicy(ctx, taskID, d.Task.ApprovedConstraintsRef)
		if err != nil {
			return public(err)
		}
	}
	role := d.Steps[delegation.StepID].Role
	if !frozen.AllowsTool(role, tool) || !current.AllowsTool(role, tool) {
		return public(contract.ErrPermission)
	}
	return nil
}

// Already accepted work may be observed while a user question is pending.
// Creating or starting more work still requires the Running state.
func waitingReadTool(name string) bool {
	switch name {
	case "inspect_inputs", "get_endpoint_tree", "get_mutation_catalog", "validate_campaign_draft", "get_campaign_status", "get_campaign_run", "wait_campaign_run", "list_findings", "get_finding_detail", "get_finding_evidence", "get_reproduction_attempt", "wait_reproduction_attempt", "get_task_report_input", "get_step_result", "stop_campaign", "stop_reproduction":
		return true
	}
	return false
}

func delegationPolicy(doc *contract.Document, d contract.Delegation) string {
	for _, plan := range doc.Plans {
		if plan.Version == d.PlanVersion {
			return plan.ConstraintsRef
		}
	}
	return ""
}

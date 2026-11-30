package autopilot

import (
	"context"
	"strings"
	"time"

	"ffuuzz/internal/autopilot/contract"
)

// ReviseGoal is a trusted user command. Planner cannot release an obligation by
// editing a plan, interpreting a chat message, or changing historical Step data.
type ReviseGoalRequest struct {
	Command
	Goal                      string
	Reason                    string
	SupersededRequiredStepIDs []string
}

func (s *TaskService) ReviseGoal(ctx context.Context, req ReviseGoalRequest) (contract.Receipt, error) {
	req.Goal, req.Reason = strings.TrimSpace(req.Goal), strings.TrimSpace(req.Reason)
	return s.mutate(ctx, req.Command, "goal_revised", struct {
		Goal, Reason string
		StepIDs      []string
	}{req.Goal, req.Reason, req.SupersededRequiredStepIDs}, false, func(doc *contract.Document) (string, error) {
		if !bounded(req.Goal, 4096) || !bounded(req.Reason, 2048) || len(req.SupersededRequiredStepIDs) > contract.MaxSteps {
			return "", contract.ErrInvalid
		}
		if len(doc.GoalRevisions) >= 8 {
			return "", contract.ErrLimit
		}
		for _, d := range doc.Delegations {
			if d.Status == "running" {
				return "", contract.ErrConflict
			}
		}
		if hasUnknownWork(doc) {
			return "", contract.ErrConflict
		}
		seen := make(map[string]bool, len(req.SupersededRequiredStepIDs))
		for _, id := range req.SupersededRequiredStepIDs {
			step, exists := doc.Steps[id]
			if !validID(id) || seen[id] || !exists || !step.Required || step.Status == "completed" || obligationSuperseded(doc, id) {
				return "", contract.ErrInvalid
			}
			seen[id] = true
		}
		if doc.Task.GoalVersion == 0 {
			doc.Task.GoalVersion = 1
		}
		doc.Task.GoalVersion++
		doc.GoalRevisions = append(doc.GoalRevisions, contract.GoalRevision{Version: doc.Task.GoalVersion, PlanVersion: doc.Task.PlanVersion, PreviousGoal: doc.Task.Goal, Goal: req.Goal, Reason: req.Reason, SupersededRequiredStepIDs: append([]string{}, req.SupersededRequiredStepIDs...), At: time.Now().UTC()})
		doc.Task.Goal = req.Goal
		if doc.Task.StartedAt.IsZero() && doc.Task.State == contract.Ready {
			doc.Task.State = contract.Planning
		}
		return doc.Task.ID, nil
	})
}

func obligationSuperseded(doc *contract.Document, stepID string) bool {
	for _, revision := range doc.GoalRevisions {
		for _, id := range revision.SupersededRequiredStepIDs {
			if id == stepID {
				return true
			}
		}
	}
	return false
}

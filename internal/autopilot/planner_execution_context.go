package autopilot

import (
	"encoding/json"

	"ffuuzz/internal/autopilot/contract"
)

type plannerExecutionCandidate struct {
	ID   string `json:"id"`
	Role string `json:"role"`
}

type plannerExecutionFailure struct {
	ID             string `json:"id"`
	Role           string `json:"role"`
	Status         string `json:"status"`
	FailureCode    string `json:"failure_code"`
	CleanupPending bool   `json:"cleanup_pending"`
}

// These bounded references help the Planner choose existing work. They grant
// no tool, input or traffic permission; admission still rechecks every effect.
type plannerExecutionContext struct {
	CurrentPlanVersion    int64                       `json:"current_plan_version"`
	NextPlanVersion       int64                       `json:"next_plan_version"`
	ReplanBudgetAvailable bool                        `json:"replan_budget_available"`
	PlanStepCount         int                         `json:"plan_step_count"`
	CandidateCount        int                         `json:"candidate_count"`
	CandidateSteps        []plannerExecutionCandidate `json:"candidate_steps"`
	Truncated             bool                        `json:"truncated"`
	OwnedWorkPending      bool                        `json:"owned_work_pending"`
	FailedStepCount       int                         `json:"failed_step_count"`
	FailedSteps           []plannerExecutionFailure   `json:"failed_steps"`
	FailedStepsTruncated  bool                        `json:"failed_steps_truncated"`
}

func projectPlannerExecution(view *contract.View) *plannerExecutionContext {
	if view == nil || view.Document.Task.StartedAt.IsZero() {
		return nil
	}
	doc := &view.Document
	brief := &plannerExecutionContext{CurrentPlanVersion: doc.Task.PlanVersion, CandidateSteps: []plannerExecutionCandidate{}, FailedSteps: []plannerExecutionFailure{},
		OwnedWorkPending: workspaceOwnedWorkActive(doc)}
	brief.ReplanBudgetAvailable = doc.Task.PlanVersion > 0 && doc.Task.PlanVersion < contract.MaxPlans &&
		len(doc.Plans) < contract.MaxPlans && doc.Task.Usage.Replans < doc.Task.Limits.Replans
	if brief.ReplanBudgetAvailable {
		brief.NextPlanVersion = doc.Task.PlanVersion + 1
	}
	for _, plan := range doc.Plans {
		if plan.Version != doc.Task.PlanVersion {
			continue
		}
		brief.PlanStepCount = len(plan.Steps)
		for _, planned := range plan.Steps {
			if obligationSuperseded(doc, planned.ID) || stepContinued(doc, planned.ID) {
				continue
			}
			if delegation, exists := findDelegation(doc, planned.ID); exists {
				switch delegation.Status {
				case "failed", "cancelled", "interrupted", "partial", "needs_input":
					if validID(planned.ID) && validRole(planned.Role) {
						brief.FailedStepCount++
						if len(brief.FailedSteps) < 8 {
							code := ""
							if delegation.Failure != nil {
								code = plannerFailureCode(delegation.Failure.Code)
							}
							brief.FailedSteps = append(brief.FailedSteps, plannerExecutionFailure{ID: planned.ID, Role: planned.Role, Status: delegation.Status, FailureCode: code, CleanupPending: delegation.CleanupPending})
						}
					}
				}
				continue
			}
			if brief.OwnedWorkPending {
				continue
			}
			step, _, err := rolePreparation(view, DelegateRoleRequest{TaskID: doc.Task.ID, PlanVersion: plan.Version, StepID: planned.ID}, doc.Task.Epoch)
			if err != nil || step.ID != planned.ID || step.Role != planned.Role || !validID(step.ID) || !validRole(step.Role) {
				continue
			}
			brief.CandidateCount++
			if len(brief.CandidateSteps) < 8 {
				brief.CandidateSteps = append(brief.CandidateSteps, plannerExecutionCandidate{ID: step.ID, Role: step.Role})
			}
		}
		break
	}
	brief.Truncated = brief.CandidateCount > len(brief.CandidateSteps)
	brief.FailedStepsTruncated = brief.FailedStepCount > len(brief.FailedSteps)
	return brief
}

func plannerFailureCode(code string) string {
	if contract.ModelFailure(code) != nil {
		return code
	}
	switch code {
	case "PERMISSION_DENIED", "BUDGET_EXHAUSTED", "BACKEND_UNAVAILABLE", "INPUTS_UNAVAILABLE", "INVALID_ROLE_RESULT", "OPERATION_FAILED", "INTERRUPTED":
		return code
	default:
		return "OPERATION_FAILED"
	}
}

// Preserve the selected goal and the exact acknowledged message batch. Only the
// advisory execution pages may shrink when escaped user text fills the envelope.
func plannerExecutionOutput(value any, brief *plannerExecutionContext) (string, error) {
	for {
		raw, err := json.Marshal(value)
		if err != nil {
			return "", contract.ErrLimit
		}
		if len(raw) <= 32<<10 {
			return string(raw), nil
		}
		if brief == nil {
			return "", contract.ErrLimit
		}
		if len(brief.CandidateSteps) > 0 {
			brief.CandidateSteps = brief.CandidateSteps[:len(brief.CandidateSteps)-1]
			brief.Truncated = true
		} else if len(brief.FailedSteps) > 0 {
			brief.FailedSteps = brief.FailedSteps[:len(brief.FailedSteps)-1]
			brief.FailedStepsTruncated = true
		} else {
			return "", contract.ErrLimit
		}
	}
}

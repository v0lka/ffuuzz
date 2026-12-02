package autopilot

import (
	"fmt"

	"ffuuzz/internal/autopilot/contract"
)

// A new version alone is not progress and must not consume replan capacity.
// Keep the ordinary conflict category for public application callers, while
// Planner can give the model a precise, fixed recovery instruction.
var errPlannerNoProgress = fmt.Errorf("proposed plan does not change accepted work: %w", contract.ErrConflict)

func admitPlannerReplan(doc *contract.Document, proposed contract.Plan) error {
	if doc.Task.StartedAt.IsZero() || doc.Task.State != contract.Running || proposed.Version != doc.Task.PlanVersion+1 ||
		proposed.ConstraintsRef != doc.Task.ApprovedConstraintsRef || len(doc.Plans) >= contract.MaxPlans ||
		doc.Task.Usage.Replans >= doc.Task.Limits.Replans {
		return nil
	}
	// A trusted goal change requires a fresh accepted version even when the
	// retained work is still suitable. The next proposal covers that revision.
	for _, revision := range doc.GoalRevisions {
		if revision.PlanVersion >= doc.Task.PlanVersion {
			return nil
		}
	}
	for _, accepted := range doc.Plans {
		if accepted.Version != doc.Task.PlanVersion || accepted.ConstraintsRef != proposed.ConstraintsRef ||
			accepted.InputVersion != proposed.InputVersion || len(accepted.Steps) != len(proposed.Steps) {
			continue
		}
		unchanged := true
		for i, old := range accepted.Steps {
			candidate := proposed.Steps[i]
			if candidate.Status != "" && candidate.Status != "pending" {
				return nil
			}
			old.Status, candidate.Status = "pending", "pending"
			// Empty dependency lists have the same graph meaning regardless of
			// the original trusted caller's nil-versus-empty representation.
			old.DependsOn = append([]string{}, old.DependsOn...)
			candidate.DependsOn = append([]string{}, candidate.DependsOn...)
			if !sameStep(old, candidate) {
				unchanged = false
				break
			}
		}
		if unchanged {
			return errPlannerNoProgress
		}
		break
	}
	return nil
}

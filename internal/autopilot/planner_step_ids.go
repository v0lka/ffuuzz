package autopilot

import (
	"slices"
	"strconv"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

type plannerStepIdentityBinding struct {
	IDs, NewIDs []string
}

// Candidate identities are deterministic names within this task, not accepted
// steps or reservations. Only PutPlan can accept them under the existing CAS,
// graph, history, permission and cumulative step-capacity checks.
func plannerStepID(taskID string, slot int) string {
	namespace, err := uuid.Parse(taskID)
	if err != nil || slot < 0 || slot >= contract.MaxSteps {
		return ""
	}
	return uuid.NewSHA1(namespace, []byte("ffuuzz:planner-step:"+strconv.Itoa(slot))).String()
}

func bindPlannerSteps(view *contract.View) plannerStepIdentityBinding {
	bound := plannerStepIdentityBinding{IDs: []string{}, NewIDs: []string{}}
	if view == nil || !validID(view.Document.Task.ID) || len(view.Document.Steps) > contract.MaxSteps {
		return bound
	}
	for id := range view.Document.Steps {
		bound.IDs = append(bound.IDs, id)
	}
	slices.Sort(bound.IDs)
	for slot := 0; slot < contract.MaxSteps && len(bound.IDs) < contract.MaxSteps; slot++ {
		id := plannerStepID(view.Document.Task.ID, slot)
		if _, exists := view.Document.Steps[id]; exists {
			continue
		}
		bound.IDs = append(bound.IDs, id)
		bound.NewIDs = append(bound.NewIDs, id)
	}
	return bound
}

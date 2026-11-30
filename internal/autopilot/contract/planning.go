package contract

import "time"

// PlanningMode is trusted creation-time intent for new analysis work. The zero
// value retains the unrestricted planning contract of existing tasks.
type PlanningMode string

const (
	PlanningModeUnrestricted  PlanningMode = ""
	PlanningModeSavedAnalysis PlanningMode = "saved_analysis"
)

func (m PlanningMode) Valid() bool {
	return m == PlanningModeUnrestricted || m == PlanningModeSavedAnalysis
}

// AllowsNewRole constrains proposed new identities, independently of each
// role's tool permissions. Existing steps and trusted continuations keep their
// accepted obligations; the host prepares its own source-bound Reporter step.
func (m PlanningMode) AllowsNewRole(role string) bool {
	switch m {
	case PlanningModeUnrestricted:
		return role == "recon" || role == "fuzzer" || role == "triage" || role == "reporter"
	case PlanningModeSavedAnalysis:
		return role == "recon"
	default:
		return false
	}
}

// InputBinding names an immutable selected snapshot or an earlier plan step.
// A future step result is resolved by the server only after that step completes.
type InputBinding struct {
	Kind   string `json:"kind"`
	ID     string `json:"id,omitempty"`
	StepID string `json:"step_id,omitempty"`
}

type PlanStepInput struct {
	InputSources        []InputBinding `json:"input_sources"`
	CompletionCondition string         `json:"completion_condition,omitempty"`
}

// GoalRevision records explicit user authority to replace the goal or waive
// historical obligations. It never rewrites the corresponding step or result.
type GoalRevision struct {
	Version                   int64     `json:"version"`
	PlanVersion               int64     `json:"plan_version"`
	PreviousGoal              string    `json:"previous_goal"`
	Goal                      string    `json:"goal"`
	Reason                    string    `json:"reason"`
	SupersededRequiredStepIDs []string  `json:"superseded_required_step_ids"`
	At                        time.Time `json:"at"`
}

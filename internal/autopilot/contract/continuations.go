package contract

import "time"

// StepContinuation records explicit user authority for a fresh inference/work
// attempt. It transfers logical obligations, never mutates earlier execution.
// Only ContinueStep creates this mapping; model plans cannot supply it.
type StepContinuation struct {
	ID                          string            `json:"id"`
	StepID                      string            `json:"step_id"`
	DelegationID                string            `json:"delegation_id"`
	PlanVersion                 int64             `json:"plan_version"`
	GoalVersion                 int64             `json:"goal_version"`
	ConstraintsRef              string            `json:"constraints_ref"`
	QuestionIDs                 []string          `json:"question_ids"`
	AnswerIDs                   []string          `json:"answer_ids"`
	Replacements                map[string]string `json:"replacements"`
	PreviousEffectsAcknowledged bool              `json:"previous_effects_acknowledged"`
	At                          time.Time         `json:"at"`
	Seq                         int64             `json:"seq"`
}

// AutopilotContinuationOption is an advisory projection, not dispatch authority.
// Empty Blocker means the answered step is ready for explicit user continuation.
type AutopilotContinuationOption struct {
	DelegationID                   string   `json:"delegation_id"`
	QuestionIDs                    []string `json:"question_ids"`
	AnswerIDs                      []string `json:"answer_ids"`
	AffectedSteps                  int      `json:"affected_steps"`
	RequiresEffectsAcknowledgement bool     `json:"requires_effects_acknowledgement"`
	Ready                          bool     `json:"ready"`
	Blocker                        string   `json:"blocker"`
}

type AutopilotContinueRequest struct {
	ExpectedRevision           int64    `json:"expected_revision"`
	DelegationID               string   `json:"delegation_id"`
	AnswerIDs                  []string `json:"answer_ids"`
	AcknowledgePreviousEffects bool     `json:"acknowledge_previous_effects"`
}

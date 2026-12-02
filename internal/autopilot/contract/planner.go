package contract

import "time"

// A turn is a bounded interaction, never a declaration of task completion.
type PlannerTurn struct {
	ID                  string       `json:"id"`
	KeyHash             string       `json:"key_hash"`
	ClaimID             string       `json:"claim_id"`
	Epoch               string       `json:"epoch"`
	Status              string       `json:"status"`
	Reply               string       `json:"reply"`
	Failure             *RoleFailure `json:"failure,omitempty"`
	PreparedPlanVersion int64        `json:"prepared_plan_version,omitempty"`
	// Private Workspace baseline survives completion retries without model authority.
	WorkspaceProgress string `json:"workspace_progress,omitempty"`
	// Host-only continuation commits with completion, before any observer reads it.
	WorkspaceNext string            `json:"workspace_next,omitempty"`
	Decisions     []PlannerDecision `json:"decisions"`
	StartedAt     time.Time         `json:"started_at"`
	FinishedAt    time.Time         `json:"finished_at,omitempty"`
}

type PlannerDecision struct {
	ID            string   `json:"id"`
	Index         int      `json:"index"`
	MessageIDs    []string `json:"message_ids"`
	GoalVersion   int64    `json:"goal_version"`
	PlanVersion   int64    `json:"plan_version"`
	SelectionHash string   `json:"selection_hash"`
	Acknowledged  bool     `json:"acknowledged"`
}

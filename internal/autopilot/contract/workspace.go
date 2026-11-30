package contract

import "time"

// Autopilot wire types are explicit projections. Never serialize Document,
// execution inputs, claims, epochs or command fingerprints to a transport.
type AutopilotTask struct {
	ID                     string       `json:"id"`
	Goal                   string       `json:"goal"`
	GoalVersion            int64        `json:"goal_version"`
	BackendID              string       `json:"backend_id"`
	State                  State        `json:"state"`
	Revision               int64        `json:"revision"`
	PlanVersion            int64        `json:"plan_version"`
	InputRefs              []string     `json:"input_refs"`
	ConstraintsRef         string       `json:"constraints_ref"`
	ApprovedConstraintsRef string       `json:"approved_constraints_ref"`
	Limits                 Limits       `json:"limits"`
	Usage                  Usage        `json:"usage"`
	CreatedAt              time.Time    `json:"created_at"`
	UpdatedAt              time.Time    `json:"updated_at"`
	StartedAt              time.Time    `json:"started_at"`
	DeadlineAt             time.Time    `json:"deadline_at"`
	ReportRef              string       `json:"report_ref"`
	PlanningMode           PlanningMode `json:"planning_mode,omitempty"`
}

type AutopilotStep struct {
	ID                string                       `json:"id"`
	Role              string                       `json:"role"`
	Objective         string                       `json:"objective"`
	DependsOn         []string                     `json:"depends_on"`
	Required          bool                         `json:"required"`
	Status            string                       `json:"status"`
	ContinuedByStepID string                       `json:"continued_by_step_id,omitempty"`
	Continuation      *AutopilotContinuationOption `json:"continuation,omitempty"`
}
type AutopilotPlan struct {
	Version        int64           `json:"version"`
	ConstraintsRef string          `json:"constraints_ref"`
	Steps          []AutopilotStep `json:"steps"`
}
type AutopilotDelegation struct {
	ID             string       `json:"id"`
	StepID         string       `json:"step_id"`
	PlanVersion    int64        `json:"plan_version"`
	Status         string       `json:"status"`
	Result         *RoleResult  `json:"result,omitempty"`
	Failure        *RoleFailure `json:"failure,omitempty"`
	CleanupPending bool         `json:"cleanup_pending"`
}
type AutopilotTurn struct {
	ID         string       `json:"id"`
	Status     string       `json:"status"`
	Reply      string       `json:"reply"`
	Failure    *RoleFailure `json:"failure,omitempty"`
	StartedAt  time.Time    `json:"started_at"`
	FinishedAt time.Time    `json:"finished_at"`
}
type AutopilotReceipt struct {
	TaskID   string `json:"task_id"`
	Kind     string `json:"kind"`
	EntityID string `json:"entity_id"`
	Revision int64  `json:"revision"`
	Seq      int64  `json:"seq"`
}
type AutopilotCommandResult struct {
	Accepted  bool              `json:"accepted"`
	Journaled bool              `json:"journaled"`
	Receipt   *AutopilotReceipt `json:"receipt,omitempty"`
	Turn      *AutopilotTurn    `json:"turn,omitempty"`
}
type AutopilotSnapshot struct {
	Task           AutopilotTask         `json:"task"`
	Watermark      int64                 `json:"watermark"`
	BudgetRevision int64                 `json:"budget_revision"`
	StopRequested  bool                  `json:"stop_requested"`
	Plans          []AutopilotPlan       `json:"plans"`
	Steps          []AutopilotStep       `json:"steps"`
	Delegations    []AutopilotDelegation `json:"delegations"`
	Resources      []Resource            `json:"resources"`
	Messages       []Message             `json:"messages"`
	Turns          []AutopilotTurn       `json:"turns"`
	Events         []Event               `json:"events"`
	AttemptRefs    []string              `json:"attempt_refs"`
	Scope          *AutopilotScope       `json:"scope,omitempty"`
	Execution      *AutopilotExecution   `json:"execution,omitempty"`
}

// Every observation includes an authoritative snapshot from the same read as
// its watermark and replay. A reset discards an expired or impossible cursor.
type AutopilotObservation struct {
	Snapshot  AutopilotSnapshot `json:"snapshot"`
	Watermark int64             `json:"watermark"`
	Events    []Event           `json:"events"`
	Reset     bool              `json:"reset"`
}
type AutopilotTarget struct {
	Origin       string   `json:"origin"`
	AllowPaths   []string `json:"allow_paths"`
	ExcludePaths []string `json:"exclude_paths"`
	Methods      []string `json:"methods"`
}
type AutopilotCredential struct {
	Ref          string   `json:"ref"`
	Destinations []string `json:"destinations"`
	Headers      []string `json:"headers"`
}

// Scope contains references to credentials, never credential values. Host code
// expands the two effect permissions into its fixed tool allowlists.
type AutopilotScope struct {
	Targets           []AutopilotTarget     `json:"targets"`
	Credentials       []AutopilotCredential `json:"credentials"`
	Redirects         string                `json:"redirects"`
	AllowFuzzing      bool                  `json:"allow_fuzzing"`
	AllowReproduction bool                  `json:"allow_reproduction"`
}
type AutopilotCreateRequest struct {
	Goal         string       `json:"goal"`
	BackendID    string       `json:"backend_id"`
	Limits       Limits       `json:"limits"`
	PlanningMode PlanningMode `json:"planning_mode,omitempty"`
}
type AutopilotConfigureRequest struct {
	ExpectedRevision int64          `json:"expected_revision"`
	RecordingIDs     []string       `json:"recording_ids"`
	Scope            AutopilotScope `json:"scope"`
}
type AutopilotStartRequest struct {
	ExpectedRevision int64  `json:"expected_revision"`
	PlanVersion      int64  `json:"plan_version"`
	ConstraintsRef   string `json:"constraints_ref"`
}
type AutopilotMessageRequest struct {
	ExpectedRevision int64  `json:"expected_revision"`
	Text             string `json:"text"`
}
type AutopilotAnswerRequest struct {
	ExpectedRevision int64  `json:"expected_revision"`
	QuestionID       string `json:"question_id"`
	Text             string `json:"text"`
}

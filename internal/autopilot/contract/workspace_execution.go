package contract

// WorkspaceCheckpoint contains only accepted command identities and approval
// metadata. It never retains a raw request key or arbitrary command body.
type WorkspaceCheckpoint struct {
	StartRef            string `json:"start_ref"`
	StartKeyHash        string `json:"start_key_hash"`
	StartRevision       int64  `json:"start_revision"`
	StartSeq            int64  `json:"start_seq"`
	StartPlanVersion    int64  `json:"start_plan_version"`
	StartConstraintsRef string `json:"start_constraints_ref"`
	StartPlannerKey     string `json:"start_planner_key"`
	WakeupKeyHash       string `json:"wakeup_key_hash"`
	WakeupPlannerKey    string `json:"wakeup_planner_key"`
	WakeupSeq           int64  `json:"wakeup_seq"`
}

type WorkspaceExecutionState string

const (
	WorkspaceExecutionRunning WorkspaceExecutionState = "running"
	WorkspaceExecutionPaused  WorkspaceExecutionState = "paused"
)

type WorkspaceExecutionPhase string

const (
	WorkspacePhaseOrchestration WorkspaceExecutionPhase = "orchestration"
	WorkspacePhasePlanner       WorkspaceExecutionPhase = "planner"
	WorkspacePhaseOwnedWork     WorkspaceExecutionPhase = "owned_work"
	WorkspacePhaseReport        WorkspaceExecutionPhase = "report"
)

// Runtime execution metadata is separate from the durable task lifecycle.
type AutopilotExecution struct {
	InstanceID string                     `json:"instance_id"`
	Revision   int64                      `json:"revision"`
	State      WorkspaceExecutionState    `json:"state"`
	Phase      WorkspaceExecutionPhase    `json:"phase"`
	Failure    *AutopilotExecutionFailure `json:"failure,omitempty"`
	Recovery   *AutopilotRecovery         `json:"recovery,omitempty"`
}

type AutopilotExecutionFailure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type AutopilotRecovery struct {
	StartRef string `json:"start_ref"`
}

type AutopilotResumeRequest struct {
	StartRef          string `json:"start_ref" binding:"required"`
	InstanceID        string `json:"instance_id" binding:"required"`
	ExecutionRevision int64  `json:"execution_revision" binding:"required"`
	ExpectedRevision  int64  `json:"expected_revision" binding:"required"`
}

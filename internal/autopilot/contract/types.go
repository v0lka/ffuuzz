// Package contract contains the storage-independent autopilot foundation.
package contract

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

var (
	ErrNotFound         = errors.New("autopilot task not found")
	ErrConflict         = errors.New("autopilot identity or revision conflict")
	ErrInvalid          = errors.New("invalid autopilot request")
	ErrStopped          = errors.New("autopilot task is stopped")
	ErrClosed           = errors.New("autopilot admission is closed")
	ErrLimit            = errors.New("autopilot retained state limit reached")
	ErrOwnership        = errors.New("autopilot runtime ownership lost")
	ErrBudget           = errors.New("autopilot task budget exhausted")
	ErrPermission       = errors.New("autopilot permission denied")
	ErrRoleResult       = errors.New("invalid autopilot role result")
	ErrRoleUnavailable  = errors.New("autopilot role capabilities unavailable")
	ErrInterrupted      = errors.New("autopilot role execution interrupted")
	ErrNoProgress       = errors.New("autopilot repeated rejected plan proposals")
	ErrReadNoProgress   = errors.New("autopilot repeated unchanged terminal result reads")
	ErrReportingPending = errors.New("autopilot Reporter has not completed its assigned interaction")
)

const (
	MaxDocumentBytes     = 2 << 20
	MaxSnapshots         = 64
	MaxOrdinarySnapshots = MaxSnapshots - 8
	MaxReportVersions    = 4
	MaxSnapshotBytes     = 4 << 20
	MaxEvents            = 128
	MaxReceipts          = 512
	MaxOrdinaryReceipts  = 384
	MaxPlans             = 4
	MaxSteps             = 32
	MaxActions           = 64
	MaxResources         = 64
	MaxMessages          = 128
	MaxPlannerTurns      = 32
	MaxPlannerDecisions  = 64
)

type State string

const (
	Planning    State = "planning"
	Ready       State = "ready"
	Running     State = "running"
	WaitingUser State = "waiting_user"
	Stopping    State = "stopping"
	Completed   State = "completed"
	Partial     State = "partial"
	Failed      State = "failed"
	Cancelled   State = "cancelled"
	Interrupted State = "interrupted"
)

func (s State) Terminal() bool {
	return s == Completed || s == Partial || s == Failed || s == Cancelled || s == Interrupted
}

type Limits struct {
	DurationSeconds int64 `json:"duration_seconds"`
	TargetAttempts  int64 `json:"target_attempts"`
	Rate            int64 `json:"rate"`
	Concurrency     int64 `json:"concurrency"`
	ModelCalls      int64 `json:"model_calls"`
	Tokens          int64 `json:"tokens"`
	ChildLaunches   int64 `json:"child_launches"`
	Replans         int64 `json:"replans"`
}

func DefaultLimits() Limits {
	return Limits{DurationSeconds: 1800, TargetAttempts: 1000, Rate: 5, Concurrency: 2, ModelCalls: 40, Tokens: 200000, ChildLaunches: 12, Replans: 3}
}

type Usage struct {
	TargetAttempts int64 `json:"target_attempts"`
	ModelCalls     int64 `json:"model_calls"`
	InputTokens    int64 `json:"input_tokens"`
	OutputTokens   int64 `json:"output_tokens"`
	ChildLaunches  int64 `json:"child_launches"`
	Replans        int64 `json:"replans"`
}

type Task struct {
	ID                     string       `json:"id"`
	Goal                   string       `json:"goal"`
	GoalVersion            int64        `json:"goal_version,omitempty"`
	InputRefs              []string     `json:"input_refs,omitempty"`
	BackendID              string       `json:"backend_id"`
	State                  State        `json:"state"`
	Revision               int64        `json:"revision"`
	PlanVersion            int64        `json:"plan_version"`
	ConstraintsRef         string       `json:"constraints_ref"`
	ApprovedConstraintsRef string       `json:"approved_constraints_ref"`
	Epoch                  string       `json:"epoch"`
	Limits                 Limits       `json:"limits"`
	Usage                  Usage        `json:"usage"`
	CreatedAt              time.Time    `json:"created_at"`
	UpdatedAt              time.Time    `json:"updated_at"`
	StartedAt              time.Time    `json:"started_at"`
	DeadlineAt             time.Time    `json:"deadline_at"`
	ReportRef              string       `json:"report_ref,omitempty"`
	PlanningMode           PlanningMode `json:"planning_mode,omitempty"`
}

type Step struct {
	ID        string          `json:"id"`
	Role      string          `json:"role"`
	Objective string          `json:"objective"`
	Input     json.RawMessage `json:"input"`
	DependsOn []string        `json:"depends_on"`
	Required  bool            `json:"required"`
	Status    string          `json:"status"`
}

type Plan struct {
	Version        int64  `json:"version"`
	ConstraintsRef string `json:"constraints_ref"`
	Steps          []Step `json:"steps"`
	InputVersion   int    `json:"input_version,omitempty"`
}

type RoleResult struct {
	SchemaVersion int             `json:"schema_version"`
	Outcome       string          `json:"outcome"`
	Summary       string          `json:"summary"`
	Data          json.RawMessage `json:"data"`
	Limitations   []string        `json:"limitations"`
	Questions     []string        `json:"questions"`
}

type Delegation struct {
	ID             string               `json:"id"`
	StepID         string               `json:"step_id"`
	PlanVersion    int64                `json:"plan_version"`
	Epoch          string               `json:"epoch"`
	Status         string               `json:"status"`
	Result         *RoleResult          `json:"result,omitempty"`
	Execution      *DelegationExecution `json:"execution,omitempty"`
	Failure        *RoleFailure         `json:"failure,omitempty"`
	CleanupPending bool                 `json:"cleanup_pending,omitempty"`
}

// Execution provenance is fixed before the child may perform inference/tools.
// ClaimID grants a single in-process dispatcher permission to start this child.
type DelegationExecution struct {
	ClaimID       string `json:"claim_id"`
	RoleID        string `json:"role_id"`
	ProfileSHA256 string `json:"profile_sha256"`
	InputSHA256   string `json:"input_sha256"`
	Input         []byte `json:"input"` // base64 preserves exact bytes through JSONB normalization
	BackendID     string `json:"backend_id"`
	ModelIdentity string `json:"model_identity"`
}

type RoleFailure struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

type Action struct {
	ID         string `json:"id"`
	StepID     string `json:"step_id"`
	Kind       string `json:"kind"`
	RequestKey string `json:"request_key"`
	Status     string `json:"status"`
}

type Resource struct {
	ID         string `json:"id"`
	ActionID   string `json:"action_id"`
	Kind       string `json:"kind"`
	ResourceID string `json:"resource_id"`
	RunID      string `json:"run_id,omitempty"`
	Status     string `json:"status"`
}

type Message struct {
	ID                 string `json:"id"`
	Kind               string `json:"kind"`
	Text               string `json:"text"`
	QuestionID         string `json:"question_id,omitempty"`
	Applied            bool   `json:"applied"`
	OriginDelegationID string `json:"origin_delegation_id,omitempty"`
}

type Event struct {
	Seq      int64     `json:"seq"`
	Revision int64     `json:"revision"`
	Kind     string    `json:"kind"`
	EntityID string    `json:"entity_id"`
	At       time.Time `json:"at"`
}

type Receipt struct {
	TaskID      string `json:"task_id"`
	KeyHash     string `json:"key_hash"`
	Fingerprint string `json:"fingerprint"`
	Kind        string `json:"kind"`
	EntityID    string `json:"entity_id"`
	Revision    int64  `json:"revision"`
	Seq         int64  `json:"seq"`
}

// Document is a bounded per-task aggregate. Entity IDs and immutable versions
// remain durable; the application mutates it only through typed commands/CAS.
// SQL reserves MaxDocumentBytes on admission so completion cannot grow its quota.
type Document struct {
	Task                     Task                        `json:"task"`
	Plans                    []Plan                      `json:"plans"`
	Steps                    map[string]Step             `json:"steps"`
	Delegations              map[string]Delegation       `json:"delegations"`
	Actions                  map[string]Action           `json:"actions"`
	Resources                map[string]Resource         `json:"resources"`
	Messages                 []Message                   `json:"messages"`
	Events                   []Event                     `json:"events"`
	Receipts                 map[string]Receipt          `json:"receipts"`
	LastSeq                  int64                       `json:"last_seq"`
	GoalRevisions            []GoalRevision              `json:"goal_revisions,omitempty"`
	PlannerTurns             map[string]PlannerTurn      `json:"planner_turns,omitempty"`
	FuzzerSteps              map[string]FuzzerStep       `json:"fuzzer_steps,omitempty"`
	ReportSeal               *ReportSeal                 `json:"report_seal,omitempty"`
	ReportPendingFactsSHA256 string                      `json:"report_pending_facts_sha256,omitempty"`
	ConstraintHistory        []string                    `json:"constraint_history,omitempty"`
	Continuations            map[string]StepContinuation `json:"continuations,omitempty"`
	WorkspaceCheckpoint      *WorkspaceCheckpoint        `json:"workspace_checkpoint,omitempty"`
}

type View struct {
	Document      Document
	StopRequested bool
	// BudgetRevision versions Usage's model/target counters independently of
	// the task document. Legacy or absent budget state starts at zero.
	BudgetRevision int64
}

// Write never dispatches effects. Key/fingerprint are hashes of stable command
// input, excluding fresh server IDs/time. A duplicate returns its first receipt.
type Write struct {
	Document         Document
	ExpectedRevision int64
	Receipt          Receipt
	Create           bool
	AllowStopped     bool
	Control          bool // Reserved capacity for terminal bookkeeping, not new work.
}

type Snapshot struct {
	ID        string    `json:"id"`
	TaskID    string    `json:"task_id"`
	Kind      string    `json:"kind"`
	SHA256    string    `json:"sha256"`
	Content   []byte    `json:"content,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
	Available bool      `json:"available"`
}

// Store is consumed by TaskService; no storage implementation enters task rules.
// Save commits document, receipt, revision and events together under CAS. Reads
// return one consistent document/watermark plus the monotonic Stop latch.
type Store interface {
	Save(context.Context, Write) (Receipt, error)
	Get(context.Context, string) (*View, error)
	List(context.Context, int, int) ([]Task, error)
	RequestStop(context.Context, string) error
	PutSnapshot(context.Context, Snapshot, string) error
	GetSnapshot(context.Context, string, string) (*Snapshot, error)
	Recover(context.Context, string) error
	Compact(context.Context, time.Time, int) (int, error)
}

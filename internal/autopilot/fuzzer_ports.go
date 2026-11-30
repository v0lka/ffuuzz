package autopilot

import (
	"context"
	"time"

	"ffuuzz/internal/autopilot/contract"
)

// FuzzerPorts adapt existing application capabilities without importing engine,
// database or model implementations into autopilot.
type FuzzerPorts struct {
	Input             func(context.Context, RoleBinding) (FuzzerInputInfo, error)
	ValidateDraft     func(context.Context, RoleBinding, FuzzerDraftRequest) (FuzzerFrozenDraft, error)
	Create            func(context.Context, RoleBinding, contract.Action, FuzzerFrozenDraft) (FuzzerOperation, error)
	Start             func(context.Context, RoleBinding, contract.Action, FuzzerFrozenDraft, string, func(context.Context, string, string) (context.Context, error)) (FuzzerOperation, error)
	Operation         func(context.Context, string) (FuzzerOperation, error)
	Run               func(context.Context, string, string) (FuzzerRun, error)
	Findings          func(context.Context, string, string, int, int) (FuzzerFindingPage, error)
	VerifyFindingRefs func(context.Context, string, string, []string) error
	Stop              func(context.Context, string, string) error
}

type FuzzerInputInfo struct {
	OperationRefs   []string              `json:"operation_refs"`
	Operations      []FuzzerOperationInfo `json:"operations"`
	MissingInputs   []string              `json:"missing_inputs"`
	MutationCatalog map[string][]string   `json:"mutation_catalog"`
}

type FuzzerOperationInfo struct {
	Ref    string `json:"ref"`
	Origin string `json:"origin"`
	Method string `json:"method"`
	Path   string `json:"path"`
}

type FuzzerDraftRequest struct {
	OperationRefs      []string `json:"operation_refs"`
	MaxTests           int      `json:"max_tests"`
	Workers            int      `json:"workers"`
	RPS                int      `json:"rps"`
	DurationSeconds    int      `json:"duration_seconds"`
	MutationCategories []string `json:"mutation_categories"`
}

type FuzzerFrozenDraft struct {
	Content                       []byte
	OperationRefs, CredentialRefs []string
}

type FuzzerOperation struct {
	ID         string `json:"id"`
	RunID      string `json:"run_id,omitempty"`
	CampaignID string `json:"campaign_id,omitempty"`
	Status     string `json:"status"`
	ErrorCode  string `json:"error_code,omitempty"`
}

type FuzzerRun struct {
	ID               string `json:"id"`
	CampaignID       string `json:"campaign_id"`
	Status           string `json:"status"`
	CompletionReason string `json:"completion_reason,omitempty"`
	Started          bool   `json:"started"`
	TestsDone        int64  `json:"tests_done"`
	FindingsN        int64  `json:"findings_total"`
}

type FuzzerFindingPage struct {
	FindingRefs []string `json:"finding_refs"`
	Offset      int      `json:"offset"`
	NextOffset  int      `json:"next_offset"`
	More        bool     `json:"more"`
}

type FuzzerOptions struct {
	PollInterval   time.Duration
	MaxWait        time.Duration
	CleanupTimeout time.Duration
}

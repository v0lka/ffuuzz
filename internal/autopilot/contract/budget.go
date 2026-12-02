package contract

import "context"

// Budget admission does not consume generic task command receipts or events.
// Usage includes outstanding reservations; unknown delivery never releases it.
type BudgetView struct {
	Usage         Usage
	Outstanding   int64
	Exhausted     bool
	PreStartCalls int64
	Estimated     bool
}

type BudgetRequest struct {
	ID           string
	TaskID       string
	TaskRevision int64
	Epoch        string
	Kind         string // target or model
	PolicyRef    string
	BackendID    string
	ResourceID   string // durable Resource.ID, not a caller-supplied external URL
	ClaimID      string `json:",omitempty"` // required only for task-owned reproduction sends
	InputTokens  int64
	OutputTokens int64
}

type BudgetPermit struct {
	ID           string
	TaskID       string
	Epoch        string
	Kind         string
	InputTokens  int64
	OutputTokens int64
	PreStart     bool
	Status       string
	Attempted    bool
	Estimated    bool
	Fresh        bool // Only a newly committed reservation authorizes an effect.
}

type BudgetSettlement struct {
	ID           string
	TaskID       string
	Epoch        string
	Attempted    bool // false requires host proof that transport was never entered
	InputTokens  int64
	OutputTokens int64
	Estimated    bool
}

type BudgetStore interface {
	ReserveBudget(context.Context, BudgetRequest) (BudgetPermit, error)
	SettleBudget(context.Context, BudgetSettlement) (BudgetPermit, error)
	GetBudget(context.Context, string) (BudgetView, error)
}

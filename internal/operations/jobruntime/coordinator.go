// Package jobruntime owns receipt acceptance, dispatch, cancellation and drain.
package jobruntime

import (
	"sync"
)

// Coordinator is shared by subject services but owns no subject stores or HTTP data.
type Coordinator struct {
	cfg              Config
	Tasks            *TaskSet
	submissionsMu    sync.Mutex
	submissions      map[string]*operationSubmission
	submissionCounts map[bool]int
}

// EncodeResult applies the application's data disclosure policy before persistence.
type Config struct {
	Ledger            Ledger
	OnBackgroundError func(error)
	EncodeResult      func(any) ([]byte, error)
}

// New receives persistence and disclosure policy explicitly; there are no fallback stores.
func New(cfg Config) *Coordinator {
	return &Coordinator{cfg: cfg, Tasks: NewTaskSet(), submissions: make(map[string]*operationSubmission), submissionCounts: make(map[bool]int)}
}

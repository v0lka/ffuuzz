package localmodel

import (
	"context"
	"errors"
	"sync"
)

// Managers owns the independently loaded chat and embedding processes.
type Managers []*Manager

// HasActiveWork observes the same owned managers that participate in shutdown.
func (m Managers) HasActiveWork() bool {
	for _, manager := range m {
		if manager.HasActiveWork() {
			return true
		}
	}
	return false
}

func (m Managers) BeginShutdown() {
	for _, manager := range m {
		manager.BeginShutdown()
	}
}

func (m Managers) Close(ctx context.Context) error {
	errs := make([]error, len(m))
	var closing sync.WaitGroup
	for i, manager := range m {
		closing.Go(func() { errs[i] = manager.Close(ctx) })
	}
	closing.Wait()
	return errors.Join(errs...)
}

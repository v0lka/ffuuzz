package app

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestRuntimeDrainsAutopilotBeforeDatabase(t *testing.T) {
	c := testComponents()
	var admissionClosed, databaseClosed atomic.Bool
	draining := make(chan struct{})
	release := make(chan struct{})
	c.Autopilot = testOperations{
		begin: func() { admissionClosed.Store(true) },
		close: func(ctx context.Context) error {
			if !admissionClosed.Load() || ctx.Err() != nil {
				return errors.New("autopilot lost its shutdown persistence window")
			}
			close(draining)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}
	c.Database = testDatabase(func() error { databaseClosed.Store(true); return nil })
	runtime, err := New(c, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- runtime.Close(context.Background()) }()
	requireSignal(t, draining)
	closedEarly := databaseClosed.Load()
	close(release)
	if err := <-done; err != nil || closedEarly || !databaseClosed.Load() {
		t.Fatal("database closed before autopilot drain", err)
	}
}

func TestPartialStartupCleanupClosesAutopilot(t *testing.T) {
	var began, drained bool
	c := Components{Autopilot: testOperations{
		begin: func() { began = true },
		close: func(context.Context) error {
			if !began {
				return errors.New("autopilot admission remained open")
			}
			drained = true
			return nil
		},
	}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := Cleanup(ctx, c); err != nil || !drained {
		t.Fatal("partial startup leaked autopilot", err)
	}
}

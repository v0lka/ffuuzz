package app

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// Canceling the first waiter must not cancel shared cleanup or later waiters.
func TestRuntimeCleanupOwnsItsContext(t *testing.T) {
	for _, mode := range []string{"already canceled", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			c := testComponents()
			entered, release := make(chan struct{}), make(chan struct{})
			c.Resolver = testCloser(func(ctx context.Context) error {
				close(entered)
				select {
				case <-release:
					return ctx.Err()
				case <-ctx.Done():
					return ctx.Err()
				}
			})
			r, err := New(c, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			if mode == "already canceled" {
				cancel()
			}
			if err = r.Close(ctx); !errors.Is(err, ctx.Err()) {
				t.Fatal(err, ctx.Err())
			}
			requireSignal(t, entered)
			close(release)
			if err = r.Close(context.Background()); err != nil {
				t.Fatal("first caller contaminated cleanup", err)
			}
		})
	}
}

// The owned budget still bounds shared cleanup when every caller can wait longer.
func TestRuntimeOwnedCleanupDeadline(t *testing.T) {
	c := testComponents()
	c.Resolver = testCloser(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
	r, err := New(c, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Close(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if err = r.Close(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("late caller lost final error", err)
	}
}

func TestRuntimeRunWaitsForOwnedCleanupDeadline(t *testing.T) {
	for _, mode := range []string{"protocol EOF", "ownership failure"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const budget, admissionDelay = 5 * time.Second, time.Second
				c := testComponents()
				c.Protocol = func(context.Context) error { return nil }
				var ownerErr error
				if mode == "ownership failure" {
					ownerErr = errors.New("owner lost")
					c.Ownership = func(context.Context) error { return ownerErr }
				}
				c.Operations = testOperations{
					// Separate waiter and cleanup deadlines using the fake clock.
					begin: func() { time.Sleep(admissionDelay) },
					close: func(context.Context) error { return nil },
				}
				c.Resolver = testCloser(func(ctx context.Context) error {
					<-ctx.Done()
					return ctx.Err()
				})
				r, err := New(c, budget)
				if err != nil {
					t.Fatal(err)
				}
				done := make(chan struct{})
				var runErr error
				var cleanupFinished bool
				go func() {
					runErr = r.Run(context.Background())
					select {
					case <-r.done:
						cleanupFinished = true
					default:
					}
					close(done)
				}()
				synctest.Wait()
				time.Sleep(budget + admissionDelay)
				<-done
				if !cleanupFinished {
					t.Error("Run returned before owned cleanup finished")
				}
				if !errors.Is(runErr, context.DeadlineExceeded) {
					t.Fatalf("cleanup deadline lost: %v", runErr)
				}
				if ownerErr != nil && !errors.Is(runErr, ownerErr) {
					t.Fatalf("ownership failure lost: %v", runErr)
				}
			})
		})
	}
}

// Startup cleanup retains the explicit budget instead of creating a zero timeout.
func TestPartialCleanupUsesExplicitContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := Cleanup(ctx, Components{Resolver: testCloser(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

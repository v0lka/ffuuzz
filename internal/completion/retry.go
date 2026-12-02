// Package completion retries known database outcomes without repeating external work.
package completion

import (
	"context"
	"errors"
	"time"
)

type permanentError struct{ error }

// Permanent preserves a terminal domain conflict instead of retrying it as an outage.
func Permanent(err error) error { return permanentError{err} }

// Retry retains the result in its owning task until acknowledgement or shutdown.
// The caller supplies a completion lifetime independent of execution cancellation.
func Retry(ctx context.Context, persist func(context.Context) error, report func(error)) error {
	notified := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		write, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := persist(write)
		cancel()
		if err == nil {
			return nil
		}
		var permanent permanentError
		if errors.As(err, &permanent) {
			return permanent.error
		}
		if !notified && report != nil {
			report(err)
		}
		notified = true
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

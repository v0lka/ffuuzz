package model

import (
	"context"
	"testing"
	"time"
)

// Nested preparation contexts must preserve stop intent independently of Err().
func TestRunInterruptionReasons(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cause error
		want  RunCompletionReason
	}{
		{"user", ErrRunUserStopped, RunUserStopped},
		{"runtime", ErrRunRuntimeShutdown, RunRuntimeShutdown},
		{"caller", nil, RunCanceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent, cancel := context.WithCancelCause(context.Background())
			ctx, done := context.WithTimeout(parent, time.Hour)
			defer done()
			cancel(tc.cause)
			if got := RunInterruptionReason(ctx); got != tc.want || !got.Valid() {
				t.Fatal(got, tc.want)
			}
			// A later shutdown cannot overwrite the user's earlier stop.
			cancel(ErrRunRuntimeShutdown)
			if got := RunInterruptionReason(ctx); got != tc.want {
				t.Fatal("first cancellation cause changed", got)
			}
		})
	}
	deadline, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	if RunInterruptionReason(deadline) != RunDurationLimit || RunCompletionReason("PRIVATE_ERROR").Valid() {
		t.Fatal("invalid completion classification")
	}
}

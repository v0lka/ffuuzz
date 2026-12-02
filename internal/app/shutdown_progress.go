package app

import (
	"context"
	"sync"
	"time"
)

// ShutdownProgress exposes lifecycle metadata, never private component errors.
// Complete means cleanup returned, not that every component stopped successfully.
type ShutdownProgress struct {
	Phase    string
	Elapsed  time.Duration
	Extended bool // The shared drain context ended; mandatory joins retain ownership.
}

// Observe a budget expiring during a required join without imposing another deadline.
func observeShutdownProgress(ctx context.Context, notify func(ShutdownProgress)) (func(string), func()) {
	if notify == nil {
		return func(string) {}, func() {}
	}
	started := time.Now()
	var mu sync.Mutex
	var phase string
	var extended, finished bool
	publish := func(next string) {
		mu.Lock()
		defer mu.Unlock()
		if finished {
			return
		}
		if next == "" {
			next = phase
		}
		if next == "" || next == phase && extended == (ctx.Err() != nil) {
			return
		}
		phase, extended = next, ctx.Err() != nil
		finished = next == "complete"
		// An optional observer cannot interrupt resource release by panicking.
		defer func() { _ = recover() }()
		notify(ShutdownProgress{Phase: phase, Elapsed: time.Since(started), Extended: extended})
	}
	stop := context.AfterFunc(ctx, func() { publish("") })
	return publish, func() { stop(); publish("complete") }
}

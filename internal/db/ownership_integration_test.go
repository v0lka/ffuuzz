package db

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// A short database stall must neither cancel the owner session nor release its lock.
func TestLiveSlowOwnershipProbePreservesSession(t *testing.T) {
	admin := performanceDatabase(t)
	runtime, err := OpenRuntime(os.Getenv("FFUUZZ_FIX_TEST_DSN"), zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = runtime.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var pid int
	if err := runtime.owner.GetContext(ctx, &pid, "SELECT pg_backend_pid()"); err != nil {
		t.Fatal(err)
	}
	lock, err := admin.DB.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback() }()
	if _, err := lock.ExecContext(ctx, "LOCK TABLE runtime_owner IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- runtime.CheckOwnership(ctx) }()
	for {
		var waiting bool
		if err := admin.DB.GetContext(ctx, &waiting, "SELECT COALESCE(wait_event_type='Lock',false) FROM pg_stat_activity WHERE pid=$1", pid); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatal("ownership probe ended before lock wait", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	time.Sleep(1500 * time.Millisecond)
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal("healthy owner was lost to a short stall", err)
	}
	if err := runtime.CheckOwnership(ctx); err != nil {
		t.Fatal("retained owner session no longer works", err)
	}
	other, err := OpenRuntime(os.Getenv("FFUUZZ_FIX_TEST_DSN"), zerolog.Nop())
	if other != nil {
		_ = other.Close()
	}
	if !errors.Is(err, ErrRuntimeOwned) {
		t.Fatal("slow probe released exclusive ownership", err)
	}
}

// A slow health read must not transfer its caller's cancellation to runtime ownership.
func TestLiveHealthCancellationPreservesOwner(t *testing.T) {
	admin := performanceDatabase(t)
	runtime, err := OpenRuntime(os.Getenv("FFUUZZ_FIX_TEST_DSN"), zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	if err := runtime.CheckOwnership(context.Background()); err != nil {
		t.Fatal(err)
	}
	lock, err := admin.DB.BeginTxx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback() }()
	if _, err = lock.Exec("LOCK TABLE runtime_owner IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	err = runtime.Ping(ctx)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("health observer did not respect its deadline", err)
	}
	if err = lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	probe, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if err = runtime.CheckOwnership(probe); err != nil {
		t.Fatal("observer cancellation released runtime ownership", err)
	}
}

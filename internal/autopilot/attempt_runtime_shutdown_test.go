package autopilot

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"ffuuzz/internal/app"
	"ffuuzz/internal/autopilot/contract"
)

type attemptShutdownDatabase chan struct{}

func (d attemptShutdownDatabase) Close() error { close(d); return nil }

func TestRuntimeRetainsSQLForAcceptedAttemptDuringShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, ledger, _, record := reservedAttemptHost(t)
		entered, cancelled, unwind := make(chan struct{}), make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(unwind) })
		defer release()
		host, err := NewAttemptHost(f.service, AttemptPorts{Prepare: func(context.Context, contract.ReproductionAttempt) (AttemptRunner, error) {
			return func(ctx context.Context, _ int) (contract.AttemptResult, error) {
				close(entered)
				<-ctx.Done()
				close(cancelled)
				<-unwind
				return contract.AttemptResult{}, ctx.Err()
			}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := host.Start(context.Background(), StartAttemptRequest{TaskID: f.id, AttemptID: record.ID}); err != nil {
			t.Fatal(err)
		}
		<-entered
		database := make(attemptShutdownDatabase)
		cleanup, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		stopped := make(chan error, 1)
		go func() { stopped <- app.Cleanup(cleanup, app.Components{Autopilot: f.service, Database: database}) }()
		<-cancelled
		<-cleanup.Done()
		synctest.Wait()
		select {
		case <-database:
			t.Fatal("SQL closed while the accepted attempt still owned execution")
		default:
		}
		release()
		if err := <-stopped; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("shared timeout was not reported", err)
		}
		<-database
		saved, err := ledger.GetAttempt(context.Background(), f.id, record.ID)
		if err != nil || saved.State != contract.AttemptCancelled || saved.Result.ErrorCode != "CANCELLED" {
			t.Fatal("shutdown did not preserve the known cancellation", saved, err)
		}
	})
}

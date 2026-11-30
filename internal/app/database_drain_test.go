package app

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"ffuuzz/internal/operations/jobruntime"
)

type shutdownReceiptLedger struct {
	*jobruntime.MemoryLedger
	closed atomic.Bool
}

func (l *shutdownReceiptLedger) Update(ctx context.Context, receipt jobruntime.Operation) error {
	if l.closed.Load() {
		return errors.New("SQL pool closed")
	}
	return l.MemoryLedger.Update(ctx, receipt)
}

func TestRuntimeKeepsSQLUntilOperationCompletionWindowEnds(t *testing.T) {
	for _, mode := range []string{"result saved", "completion budget expires"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const budget = 20 * time.Millisecond
				c := testComponents()
				ledger := &shutdownReceiptLedger{MemoryLedger: jobruntime.NewMemoryLedger()}
				operations := jobruntime.New(jobruntime.Config{Ledger: ledger})
				c.Operations = operations
				writeResult := make(chan struct{})
				release := sync.OnceFunc(func() { close(writeResult) })
				defer release()
				submission := jobruntime.Submission{Operation: jobruntime.Operation{
					ID: "receipt", KeyHash: "key", Fingerprint: "fingerprint", Kind: "fixture", Status: "QUEUED",
				}}
				if _, err := operations.Submit(context.Background(), submission, func(ctx context.Context) (string, any, error) {
					<-ctx.Done()
					<-writeResult
					return "known-result", nil, nil
				}); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				c.Database = testDatabase(func() error { ledger.closed.Store(true); return nil })
				runtime, err := New(c, budget)
				if err != nil {
					t.Fatal(err)
				}
				closed := make(chan error, 1)
				go func() { closed <- runtime.Close(context.Background()) }()
				synctest.Wait()
				time.Sleep(2 * budget)
				synctest.Wait()
				if ledger.closed.Load() {
					t.Fatal("SQL closed during the operation's final write window")
				}

				// A completed write releases SQL early; a stuck effect only owns its bounded window.
				if mode == "result saved" {
					release()
				} else {
					time.Sleep(5 * time.Second)
				}
				synctest.Wait()
				select {
				case err := <-closed:
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatal("shared timeout was not reported", err)
					}
				default:
					t.Fatal("shutdown did not finish after the completion window")
				}
				status := "RUNNING"
				if mode == "result saved" {
					status = "COMPLETED"
				}
				receipt, err := ledger.Get(context.Background(), submission.Operation.ID)
				if !ledger.closed.Load() || err != nil || receipt == nil || receipt.Status != status {
					t.Fatalf("database closed=%v, receipt=%+v, error=%v", ledger.closed.Load(), receipt, err)
				}
			})
		})
	}
}

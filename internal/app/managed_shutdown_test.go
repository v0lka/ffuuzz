package app

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestManagedShutdownWaitsForLateSQLAndProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := testComponents()
		sqlEntered, sqlReturned := make(chan struct{}), make(chan struct{})
		processEntered := make(chan struct{})
		releaseSQL, releaseProcess := make(chan struct{}), make(chan struct{})
		unblockSQL := sync.OnceFunc(func() { close(releaseSQL) })
		unblockProcess := sync.OnceFunc(func() { close(releaseProcess) })
		defer unblockSQL()
		defer unblockProcess()
		sqlErr := errors.New("PRIVATE_SQL_CLOSE_CANARY")
		processErr := errors.New("PRIVATE_PROCESS_CLOSE_CANARY")
		var sqlCalls, processCalls atomic.Int32
		c.Database = testDatabase(func() error {
			sqlCalls.Add(1)
			close(sqlEntered)
			<-releaseSQL
			close(sqlReturned)
			return sqlErr
		})
		c.DatabaseProcess = testCloser(func(ctx context.Context) error {
			processCalls.Add(1)
			select {
			case <-sqlReturned:
			default:
				t.Error("process stopped before SQL close returned")
			}
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) != 30*time.Second || ctx.Err() != nil {
				t.Error("process did not receive a fresh 30-second budget")
			}
			close(processEntered)
			<-releaseProcess
			return processErr
		})
		r, err := New(c, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		wait, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		firstDone := make(chan error, 1)
		go func() { firstDone <- r.Close(wait) }()
		synctest.Wait()
		select {
		case <-sqlEntered:
		default:
			t.Fatal("SQL close did not start")
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if err := <-firstDone; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("caller did not retain its wait deadline", err)
		}
		select {
		case <-r.done:
			t.Fatal("managed cleanup finished while SQL close was pending")
		default:
		}
		if processCalls.Load() != 0 {
			t.Fatal("process stopped while SQL close was pending")
		}

		const callers = 8
		results := make(chan error, callers)
		for range callers {
			go func() { results <- r.Close(context.Background()) }()
		}
		unblockSQL()
		synctest.Wait()
		select {
		case <-processEntered:
		default:
			t.Fatal("process close did not follow SQL close")
		}
		select {
		case <-r.done:
			t.Fatal("managed cleanup finished before process close returned")
		default:
		}
		unblockProcess()
		synctest.Wait()
		for range callers {
			err := <-results
			if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, sqlErr) || !errors.Is(err, processErr) {
				t.Fatal("managed cleanup lost a failure", err)
			}
			if strings.Contains(err.Error(), "PRIVATE_") {
				t.Fatal("managed cleanup exposed private causes", err)
			}
		}
		if sqlCalls.Load() != 1 || processCalls.Load() != 1 {
			t.Fatal("concurrent waiters repeated cleanup", sqlCalls.Load(), processCalls.Load())
		}
	})
}

func TestManagedRunWaitsForProcessStopResult(t *testing.T) {
	for _, late := range []bool{false, true} {
		name := "context respected"
		if late {
			name = "late acknowledgement"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := testComponents()
				c.Protocol = func(context.Context) error { return nil }
				c.Resolver = testCloser(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
				processEntered, releaseProcess := make(chan struct{}), make(chan struct{})
				unblockProcess := sync.OnceFunc(func() { close(releaseProcess) })
				defer unblockProcess()
				var sqlClosed atomic.Bool
				c.Database = testDatabase(func() error { sqlClosed.Store(true); return nil })
				c.DatabaseProcess = testCloser(func(ctx context.Context) error {
					if !sqlClosed.Load() || ctx.Err() != nil {
						t.Error("process close preceded SQL close or inherited cancellation")
					}
					deadline, ok := ctx.Deadline()
					if !ok || time.Until(deadline) != 30*time.Second {
						t.Error("process close lost its full budget")
					}
					close(processEntered)
					<-ctx.Done()
					if late {
						<-releaseProcess
						return nil
					}
					return ctx.Err()
				})
				r, err := New(c, time.Second)
				if err != nil {
					t.Fatal(err)
				}
				result := make(chan error, 1)
				go func() { result <- r.Run(context.Background()) }()
				synctest.Wait()
				time.Sleep(time.Second)
				synctest.Wait()
				select {
				case <-processEntered:
				default:
					t.Fatal("process close did not start after the drain deadline")
				}
				time.Sleep(29 * time.Second)
				synctest.Wait()
				select {
				case <-r.done:
					t.Fatal("runtime finished before the process stop budget")
				default:
				}
				time.Sleep(time.Second)
				synctest.Wait()
				if late {
					select {
					case <-r.done:
						t.Fatal("runtime mistook process timeout for its acknowledgement")
					default:
					}
					unblockProcess()
					synctest.Wait()
				}
				if err := <-result; !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal("runtime lost the cleanup deadline", err)
				} else if !strings.Contains(err.Error(), "database process shutdown failed") {
					t.Fatal("runtime lost the process stop failure", err)
				}
				select {
				case <-r.done:
				default:
					t.Fatal("Run returned before mandatory cleanup finished")
				}
			})
		})
	}
}

func TestManagedPartialCleanupStopsProcess(t *testing.T) {
	for _, scenario := range []string{"process only", "canceled before SQL", "canceled during SQL"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if scenario == "canceled before SQL" {
					cancel()
				}
				var sqlClosed bool
				var processCalls int
				sqlErr := errors.New("PRIVATE_PARTIAL_SQL_CANARY")
				processErr := errors.New("PRIVATE_PARTIAL_PROCESS_CANARY")
				c := Components{DatabaseProcess: testCloser(func(ctx context.Context) error {
					processCalls++
					if scenario == "canceled during SQL" && !sqlClosed {
						t.Error("partial cleanup stopped process before SQL close")
					}
					deadline, ok := ctx.Deadline()
					if !ok || time.Until(deadline) != 30*time.Second || ctx.Err() != nil {
						t.Error("partial cleanup reused its canceled context")
					}
					if scenario != "process only" {
						return processErr
					}
					return nil
				})}
				if scenario == "canceled during SQL" {
					c.Database = testDatabase(func() error {
						cancel()
						time.Sleep(time.Second)
						sqlClosed = true
						return sqlErr
					})
				}
				err := Cleanup(ctx, c)
				if processCalls != 1 {
					t.Fatal("partial cleanup lost the owned process")
				}
				if scenario == "process only" {
					if err != nil {
						t.Fatal(err)
					}
					return
				}
				if !errors.Is(err, processErr) || scenario == "canceled during SQL" && !errors.Is(err, sqlErr) {
					t.Fatal("partial cleanup lost its failures", err)
				}
				if strings.Contains(err.Error(), "PRIVATE_") {
					t.Fatal("partial cleanup exposed private causes", err)
				}
			})
		})
	}
}

func TestExternalSQLCloseRetainsShutdownDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := testComponents()
		sqlEntered, releaseSQL := make(chan struct{}), make(chan struct{})
		unblockSQL := sync.OnceFunc(func() { close(releaseSQL) })
		defer unblockSQL()
		c.Database = testDatabase(func() error { close(sqlEntered); <-releaseSQL; return nil })
		r, err := New(c, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		result := make(chan error, 1)
		go func() { result <- r.Close(context.Background()) }()
		synctest.Wait()
		select {
		case <-sqlEntered:
		default:
			t.Fatal("SQL close did not start")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if err := <-result; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("external SQL close lost its deadline", err)
		}
		select {
		case <-r.done:
		default:
			t.Fatal("external cleanup unexpectedly waits for SQL acknowledgement")
		}
		unblockSQL()
		synctest.Wait()
	})
}

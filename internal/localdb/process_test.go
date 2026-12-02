//go:build darwin || linux

package localdb

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// An inert child verifies process ownership without starting a database service.
func TestLocalDBProcessHelper(t *testing.T) {
	if len(os.Args) == 0 || !strings.HasPrefix(os.Args[len(os.Args)-1], "localdb-child") {
		return
	}
	for _, key := range []string{"PGPASSWORD", "DYLD_LIBRARY_PATH", "FFUUZZ_API_TOKEN"} {
		if _, exists := os.LookupEnv(key); exists {
			os.Exit(3)
		}
	}
	stop := make(chan os.Signal, 1)
	if os.Args[len(os.Args)-1] == "localdb-child-ignore" {
		signal.Ignore(os.Interrupt)
		signal.Notify(stop, syscall.SIGUSR1)
	} else {
		signal.Notify(stop, os.Interrupt)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), "helper-ready"), []byte("ready"), 0o600); err != nil {
		os.Exit(4)
	}
	<-stop
	os.Exit(0)
}

func helperManager(t *testing.T, ignore bool) *Manager {
	t.Helper()
	m := testManager(t)
	m.profile = profileFixture(t)
	m.cluster.SystemIdentifier = "123456789"
	m.data = filepath.Join(m.profile, "pgdata")
	if err := os.Mkdir(m.data, 0o700); err != nil {
		t.Fatal(err)
	}
	controlDataFixture(t, m, m.cluster.SystemIdentifier, "shut down")
	var err error
	m.lock, err = lockProfile(m.profile)
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	arg := "localdb-child"
	if ignore {
		arg += "-ignore"
	}
	if err := m.spawn(executable, []string{"-test.run=^TestLocalDBProcessHelper$", "--", arg}, false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if m.process != nil {
			_ = m.process.command.Process.Kill() // Only the handle created by this test.
			<-m.process.done
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = m.Close(ctx)
		// These inert helpers contain no PostgreSQL data. Failed-shutdown tests
		// deliberately retain the lease; release only this fixture's test handle.
		if m.lock != nil {
			_ = unlockProfile(m.lock)
			m.lock = nil
		}
	})
	waitForFile(t, filepath.Join(m.profile, "helper-ready"), 10*time.Second)
	return m
}

func controlDataFixture(t *testing.T, m *Manager, identifier, state string) {
	t.Helper()
	if m.bundle == "" {
		m.bundle = filepath.Join(t.TempDir(), "Contents")
	}
	program := m.program("pg_controldata")
	if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
		t.Fatal(err)
	}
	// The fake bundled utility also checks its private argv and clean environment.
	script := "#!/bin/sh\n" +
		"[ \"$1\" = '-D' ] && [ \"$2\" = \"$HOME/pgdata\" ] || exit 31\n" +
		"[ \"${PGPASSWORD+x}${DYLD_LIBRARY_PATH+x}${FFUUZZ_API_TOKEN+x}\" = '' ] || exit 32\n" +
		": > \"$HOME/control-probe\"\n" +
		"printf 'Database system identifier: %s\\nDatabase cluster state: %s\\n' '" + identifier + "' '" + state + "'\n"
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

func preserveLaunchFixture(t *testing.T, m *Manager) string {
	t.Helper()
	m.launch = &launchRecord{Schema: 1, ProfileID: strings.Repeat("a", 64), Nonce: strings.Repeat("b", 64), DataDir: m.data}
	path := filepath.Join(m.profile, "launch.json")
	if err := writePrivateJSON(path, m.launch); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPostmasterShutdownRequiresCleanExitAndControlIdentity(t *testing.T) {
	for _, scenario := range []string{"nonzero exit", "unknown state", "wrong identity", "missing control utility", "canceled attestation"} {
		t.Run(scenario, func(t *testing.T) {
			m := helperManager(t, false)
			launch := preserveLaunchFixture(t, m)
			if scenario == "nonzero exit" {
				if err := m.process.command.Process.Kill(); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := m.process.command.Process.Signal(os.Interrupt); err != nil {
					t.Fatal(err)
				}
			}
			<-m.process.done
			ctx := context.Background()
			switch scenario {
			case "unknown state":
				controlDataFixture(t, m, m.cluster.SystemIdentifier, "in production")
			case "wrong identity":
				controlDataFixture(t, m, "987654321", "shut down")
			case "missing control utility":
				if err := os.Remove(m.program("pg_controldata")); err != nil {
					t.Fatal(err)
				}
			case "canceled attestation":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			if err := m.Close(ctx); err == nil {
				t.Fatal("unconfirmed shutdown reported success")
			}
			if m.process == nil || m.closed {
				t.Fatal("unconfirmed process ownership was discarded")
			}
			assertLeaseHeld(t, m)
			if _, err := os.Stat(launch); err != nil {
				t.Fatal("recovery record was removed")
			}
		})
	}
}

func TestCanceledInitializationDoesNotClaimPostmasterShutdown(t *testing.T) {
	m := helperManager(t, true)
	m.process.initialization = true
	if err := os.Remove(m.program("pg_controldata")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.waitTool(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("init wait = %v", err)
	}
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer closeCancel()
	if err := m.Close(closeCtx); err != nil {
		t.Fatalf("canceled initdb cleanup: %v", err)
	}
	if m.process != nil || m.lock != nil {
		t.Fatal("canceled initdb retained a finished child")
	}
}

func waitForFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("owned helper did not become ready")
}

func assertLeaseHeld(t *testing.T, m *Manager) {
	t.Helper()
	lease, err := lockProfile(m.profile)
	if lease != nil {
		_ = unlockProfile(lease)
	}
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("profile lease released too soon: %v", err)
	}
}

func TestCanceledStartupDoesNotKillOwnedProcess(t *testing.T) {
	t.Setenv("PGPASSWORD", "must-not-inherit")
	t.Setenv("DYLD_LIBRARY_PATH", "/must-not-inherit")
	t.Setenv("FFUUZZ_API_TOKEN", "must-not-inherit")
	m := helperManager(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.waitTool(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("startup cancellation lost: %v", err)
	}
	if m.process == nil || m.process.exited() {
		t.Fatal("startup context killed process")
	}
	assertLeaseHeld(t, m)
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer closeCancel()
	if err := m.Close(closeCtx); err != nil {
		t.Fatal(err)
	}
	if m.process != nil || m.lock != nil {
		t.Fatal("Close did not finish process ownership")
	}
	lease, err := lockProfile(m.profile)
	if err != nil {
		t.Fatal("profile lease not released after process exit")
	}
	if err := unlockProfile(lease); err != nil {
		t.Fatal(err)
	}
}

func TestCloseTimeoutRetainsProcessAndLease(t *testing.T) {
	m := helperManager(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if err := m.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close = %v", err)
	}
	if m.process == nil || m.process.exited() {
		t.Fatal("timed-out Close lost process")
	}
	assertLeaseHeld(t, m)
	if err := m.process.command.Process.Signal(syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	<-m.process.done
	if err := m.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m.process != nil || m.lock != nil {
		t.Fatal("Close retry did not release ownership")
	}
}

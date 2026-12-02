//go:build darwin

package localdb

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// These opt-in checks use only a shipped bundle and newly created private data.
// No existing database, service, profile or model is used by this fixture.
func liveBundle(t *testing.T) string {
	t.Helper()
	bundle := os.Getenv("FFUUZZ_LOCALDB_TEST_BUNDLE")
	if bundle == "" {
		t.Skip("set FFUUZZ_LOCALDB_TEST_BUNDLE to verified .app/Contents")
	}
	if runtime.GOARCH != "arm64" || os.Geteuid() == 0 {
		t.Skip("bundled acceptance requires non-root macOS arm64")
	}
	if !filepath.IsAbs(bundle) || filepath.Base(bundle) != "Contents" {
		t.Fatal("fixture requires an absolute Contents path")
	}
	return bundle
}

func acceptanceProfile(t *testing.T) string {
	t.Helper()
	profile, err := os.MkdirTemp("", "ffuuzz-localdb-acceptance-")
	if err != nil {
		t.Fatal(err)
	}
	profile, err = privateProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Never let test cleanup remove data from a still-running or ambiguous server.
		for _, directory := range []string{"cluster", ".bootstrap"} {
			if _, err := os.Lstat(filepath.Join(profile, directory, "pgdata", "postmaster.pid")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("private acceptance profile retained because PostgreSQL has not acknowledged exit: %s", profile)
				return
			}
		}
		if err := os.RemoveAll(profile); err != nil {
			t.Error(err)
		}
	})
	return profile
}

func liveManager(t *testing.T, bundle, profile string) *Manager {
	t.Helper()
	m, err := New(Config{BundleDir: bundle, ProfileDir: profile})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := m.Close(ctx); err != nil {
			t.Errorf("owned database cleanup: %s", Code(err))
		}
	})
	return m
}

func liveStart(t *testing.T, m *Manager) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	dsn, err := m.Start(ctx)
	if err != nil {
		t.Fatalf("managed Start: %s (%v)", Code(err), err)
	}
	return dsn
}

func liveConnection(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	database, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal("managed application DSN was rejected")
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

func closeLive(t *testing.T, m *Manager) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := m.Close(ctx); err != nil {
		t.Fatalf("managed Close: %s", Code(err))
	}
}

func TestLiveLocalDBBundled(t *testing.T) {
	bundle := liveBundle(t)
	cleanPGEnvironment(t)
	profile := acceptanceProfile(t)
	m := liveManager(t, bundle, profile)
	startCtx, cancelStart := context.WithTimeout(t.Context(), 90*time.Second)
	dsn, err := m.Start(startCtx)
	cancelStart()
	if err != nil {
		t.Fatalf("managed Start: %s (%v)", Code(err), err)
	}
	connection := liveConnection(t, dsn)
	var user, addresses, sockets string
	var superuser, createdb, createrole, replication bool
	err = connection.QueryRowContext(t.Context(), "SELECT current_user,rolsuper,rolcreatedb,rolcreaterole,rolreplication FROM pg_roles WHERE rolname=current_user").
		Scan(&user, &superuser, &createdb, &createrole, &replication)
	if err != nil {
		t.Fatalf("application connection after startup context cancellation: %v", err)
	}
	admin, err := managerConnection(m.cluster, m.socket, "postgres")
	if err != nil {
		t.Fatal(err)
	}
	err = admin.QueryRowContext(t.Context(), "SELECT current_setting('listen_addresses'),current_setting('unix_socket_directories')").Scan(&addresses, &sockets)
	_ = admin.Close()
	if err != nil {
		t.Fatal(err)
	}
	if user != appRole || superuser || createdb || createrole || replication || addresses != "" || sockets != m.socket {
		t.Fatal("application role or private Unix-only configuration was not enforced")
	}
	if _, err := connection.ExecContext(t.Context(), "CREATE TABLE localdb_acceptance_marker (value text PRIMARY KEY); INSERT INTO localdb_acceptance_marker VALUES ('preserved')"); err != nil {
		t.Fatal(err)
	}
	if again, err := m.Start(t.Context()); err != nil || again != dsn {
		t.Fatalf("repeat Start: %v", err)
	}
	other := liveManager(t, bundle, profile)
	if _, err := other.Start(t.Context()); !errors.Is(err, ErrBusy) {
		t.Fatalf("second owner accepted: %v", err)
	}
	identifier, socket := m.cluster.SystemIdentifier, m.socket
	pid := m.process.command.Process.Pid
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
	closeLive(t, m)
	if _, alive, err := processBirth(pid); err != nil || alive {
		t.Fatal("Close returned before owned postmaster exit")
	}
	if _, err := os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("owned socket directory survived successful Close")
	}

	reopened := liveManager(t, bundle, profile)
	reconnected := liveConnection(t, liveStart(t, reopened))
	var marker string
	if err := reconnected.QueryRowContext(t.Context(), "SELECT value FROM localdb_acceptance_marker").Scan(&marker); err != nil || marker != "preserved" || reopened.cluster.SystemIdentifier != identifier {
		t.Fatalf("profile data was not preserved: %v", err)
	}
	if err := reconnected.Close(); err != nil {
		t.Fatal(err)
	}
	closeLive(t, reopened)
	versionPath := filepath.Join(profile, "cluster", "pgdata", "PG_VERSION")
	if err := os.WriteFile(versionPath, []byte("17\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mismatch := liveManager(t, bundle, profile)
	if _, err := mismatch.Start(t.Context()); !errors.Is(err, ErrVersion) || mismatch.process != nil {
		t.Fatalf("major mismatch was not refused before process start: %v", err)
	}
	closeLive(t, mismatch)
	if err := os.WriteFile(versionPath, []byte("16\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLocalDBOrphanHelper(t *testing.T) {
	if os.Getenv("FFUUZZ_LOCALDB_ORPHAN_HELPER") != "1" {
		return
	}
	os.Exit(runOrphanFixture())
}

func runOrphanFixture() int {
	m, err := New(Config{BundleDir: os.Getenv("FFUUZZ_LOCALDB_TEST_BUNDLE"), ProfileDir: os.Getenv("FFUUZZ_LOCALDB_ORPHAN_PROFILE")})
	if err != nil {
		return 11
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = m.Close(ctx)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	dsn, err := m.Start(ctx)
	if err != nil {
		return 12
	}
	connection, err := sql.Open("postgres", dsn)
	if err != nil {
		return 13
	}
	defer func() { _ = connection.Close() }()
	if _, err := connection.ExecContext(ctx, "CREATE TABLE orphan_acceptance_marker (value text); INSERT INTO orphan_acceptance_marker VALUES ('recovered')"); err != nil {
		return 14
	}
	if err := connection.Close(); err != nil {
		return 15
	}
	if err := os.WriteFile(filepath.Join(m.profile, "orphan-ready"), []byte("ready"), 0o600); err != nil {
		return 16
	}
	for {
		time.Sleep(time.Hour)
	}
}

func TestLiveLocalDBOwnedOrphanRecovery(t *testing.T) {
	bundle := liveBundle(t)
	cleanPGEnvironment(t)
	profile := acceptanceProfile(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(executable, "-test.run=^TestLocalDBOrphanHelper$", "-test.timeout=3m")
	helper.Env = append(processEnvironment(profile), "FFUUZZ_LOCALDB_ORPHAN_HELPER=1", "FFUUZZ_LOCALDB_TEST_BUNDLE="+bundle, "FFUUZZ_LOCALDB_ORPHAN_PROFILE="+profile)
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = helper.Wait()
		close(done)
	}()
	finished := false
	t.Cleanup(func() {
		if !finished {
			_ = helper.Process.Kill()
			<-done
		}
	})
	deadline := time.Now().Add(100 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(profile, "orphan-ready")); err == nil {
			ready = true
			break
		}
		select {
		case <-done:
			finished = true
			t.Fatalf("owned helper failed before readiness: %v", waitErr)
		case <-time.After(25 * time.Millisecond):
		}
	}
	if !ready {
		t.Fatal("owned orphan fixture did not start")
	}
	var previous launchRecord
	if err := readPrivateJSON(filepath.Join(profile, "cluster", "launch.json"), &previous); err != nil {
		t.Fatal(err)
	}
	if err := helper.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-done
	finished = true

	recovered := liveManager(t, bundle, profile)
	database := liveConnection(t, liveStart(t, recovered))
	if recovered.adopted == nil || recovered.adopted.PID != previous.PID || recovered.adopted.StartMicros != previous.StartMicros {
		t.Fatal("authenticated orphan was replaced instead of adopted")
	}
	var marker string
	if err := database.QueryRowContext(t.Context(), "SELECT value FROM orphan_acceptance_marker").Scan(&marker); err != nil || marker != "recovered" {
		t.Fatalf("orphan data not retained: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	closeLive(t, recovered)
	if _, alive, err := processBirth(previous.PID); err != nil || alive {
		t.Fatal("adopted postmaster still running after Close")
	}
	if _, err := os.Lstat(previous.SocketDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("adopted socket not removed after shutdown")
	}
}

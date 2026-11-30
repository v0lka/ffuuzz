package localdb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/lib/pq"
)

func cleanPGEnvironment(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "PG") || strings.HasPrefix(name, "SSLPG") {
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Setenv(name, value) })
		}
	}
}

func testManager(t *testing.T) *Manager {
	t.Helper()
	m, err := New(Config{BundleDir: filepath.Join(t.TempDir(), "Contents"), ProfileDir: filepath.Join(t.TempDir(), "profile")})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestNewIsPassive(t *testing.T) {
	m := testManager(t)
	for _, path := range []string{m.config.BundleDir, m.config.ProfileDir} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("New touched a configured path: %v", err)
		}
	}
	if err := m.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("Start after Close: %v", err)
	}
	if _, err := os.Lstat(m.config.ProfileDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Close of passive manager touched profile: %v", err)
	}
}

func TestNewDefaultAndInvalidPaths(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m, err := New(Config{BundleDir: "/Applications/FFUUZZ.app/Contents"})
	if err != nil {
		t.Fatal(err)
	}
	base, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if m.config.ProfileDir != filepath.Join(base, "FFUUZZ", "profiles", "default") {
		t.Fatal("unexpected default profile")
	}
	for _, config := range []Config{
		{BundleDir: "Contents", ProfileDir: "/tmp/profile"},
		{BundleDir: "/Applications/FFUUZZ.app", ProfileDir: "/tmp/profile"},
		{BundleDir: "/Applications/FFUUZZ.app/Contents", ProfileDir: "profile"},
		{BundleDir: "/Applications/FFUUZZ.app/Contents", ProfileDir: "/"},
	} {
		if _, err := New(config); !errors.Is(err, ErrConfig) {
			t.Fatalf("accepted unsafe configuration: %v", err)
		}
	}
}

func TestSafeErrorCodes(t *testing.T) {
	for _, test := range []struct {
		err  error
		code string
	}{
		{nil, ""}, {ErrBusy, "PROFILE_IN_USE"}, {ErrPermission, "PROFILE_UNSAFE"},
		{ErrConfig, "PROFILE_UNSAFE"}, {ErrIncomplete, "PROFILE_UNSAFE"}, {ErrOrphan, "PROFILE_UNSAFE"},
		{ErrIntegrity, "RUNTIME_INTEGRITY"}, {ErrUnsupported, "RUNTIME_INTEGRITY"},
		{ErrVersion, "VERSION_MISMATCH"}, {ErrDiskFull, "DISK_FULL"},
		{context.Canceled, "DATABASE_START_FAILED"}, {ErrUnavailable, "DATABASE_START_FAILED"},
		{errors.New("private password and /private/profile"), "DATABASE_START_FAILED"},
	} {
		err := test.err
		if err != nil {
			err = fmt.Errorf("private details: %w", err)
		}
		if got := Code(err); got != test.code {
			t.Fatalf("Code = %q, want %q", got, test.code)
		}
	}
}

func TestApplicationDSNIsPrivateAndParseable(t *testing.T) {
	cleanPGEnvironment(t)
	t.Setenv("PGHOST", "unrelated.example")
	t.Setenv("PGDATABASE", "personal")
	t.Setenv("PGUSER", "personal")
	t.Setenv("PGPASSWORD", "personal")
	t.Setenv("PGSERVICE", "personal")
	t.Setenv("PGSERVICEFILE", "/missing/personal-service")
	t.Setenv("PGPASSFILE", "/missing/personal-passfile")
	t.Setenv("PGOPTIONS", "-c search_path=personal")
	t.Setenv("PGSSLNEGOTIATION", "direct")
	t.Setenv("PGMINPROTOCOLVERSION", "3.2")
	t.Setenv("PGMAXPROTOCOLVERSION", "3.2")
	if err := validateApplicationEnvironment(); err != nil {
		t.Fatalf("environment validation: %v", err)
	}
	const socket = "/private/tmp/ffuuzz-pg-test"
	config, err := pq.NewConfig(applicationDSN(clusterMetadata{AppPassword: "test-password"}, socket))
	if err != nil {
		t.Fatalf("application DSN cannot be consumed by SQL driver: %v", err)
	}
	if config.Host != socket || config.Hostaddr.IsValid() || len(config.Multi) != 0 ||
		config.Database != appDB || config.User != appRole || config.Password != "test-password" ||
		config.Passfile != "/dev/null" || config.Service != "" || config.Options != "" ||
		config.SSLMode != pq.SSLModeDisable || len(config.Runtime) != 0 {
		t.Fatal("application DSN did not pin the private connection")
	}
}

func TestApplicationDSNQuotesPrivateValues(t *testing.T) {
	cleanPGEnvironment(t)
	const socket = `/private/tmp/ffuuzz-pg-a b'c\d`
	const password = `a b'c\d`
	config, err := pq.NewConfig(applicationDSN(clusterMetadata{AppPassword: password}, socket))
	if err != nil || config.Host != socket || config.Password != password || config.Service != "" || config.Options != "" {
		t.Fatalf("private path and credentials were not preserved literally: %v", err)
	}
}

func TestUnsafeAmbientTargetsFailBeforeCreatingProfile(t *testing.T) {
	cleanPGEnvironment(t)
	for _, test := range []struct{ name, value string }{
		{"PGHOSTADDR", "127.0.0.1"}, {"PGHOST", "host1,host2"}, {"PGPORT", "5432,5433"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(test.name, test.value)
			// A multi-port value alone does not add an alternate target.
			if test.name == "PGPORT" {
				t.Setenv("PGHOST", "host1,host2")
			}
			m := testManager(t)
			if _, err := m.Start(context.Background()); !errors.Is(err, ErrConfig) {
				t.Fatalf("unsafe environment was accepted on %s: %v", runtime.GOOS, err)
			}
			if _, err := os.Lstat(m.config.ProfileDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("unsafe environment created a profile")
			}
		})
	}
}

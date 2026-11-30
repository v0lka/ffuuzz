// Package localdb owns one private bundled PostgreSQL cluster, never an external DSN.
package localdb

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
)

var (
	ErrUnsupported = errors.New("managed PostgreSQL requires macOS arm64")
	ErrConfig      = errors.New("invalid managed PostgreSQL configuration")
	ErrIntegrity   = errors.New("bundled PostgreSQL integrity check failed")
	ErrPermission  = errors.New("managed PostgreSQL profile must be private to this account")
	ErrBusy        = errors.New("managed PostgreSQL profile is already in use")
	ErrVersion     = errors.New("managed PostgreSQL major or runtime version is incompatible")
	ErrIncomplete  = errors.New("incomplete managed PostgreSQL initialization; profile preserved")
	ErrOrphan      = errors.New("unverified PostgreSQL process; profile preserved without signalling it")
	ErrUnavailable = errors.New("managed PostgreSQL is unavailable")
	ErrClosed      = errors.New("managed PostgreSQL manager is closed")
	ErrDiskFull    = errors.New("managed PostgreSQL has no free disk space")
)

// Code exposes a fixed UI diagnostic without private errors, paths or credentials.
func Code(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrBusy):
		return "PROFILE_IN_USE"
	case errors.Is(err, ErrPermission), errors.Is(err, ErrConfig), errors.Is(err, ErrIncomplete), errors.Is(err, ErrOrphan):
		return "PROFILE_UNSAFE"
	case errors.Is(err, ErrIntegrity), errors.Is(err, ErrUnsupported):
		return "RUNTIME_INTEGRITY"
	case errors.Is(err, ErrVersion):
		return "VERSION_MISMATCH"
	case errors.Is(err, ErrDiskFull):
		return "DISK_FULL"
	default:
		return "DATABASE_START_FAILED"
	}
}

type Config struct {
	BundleDir  string // Absolute .app/Contents, containing the verified runtime.
	ProfileDir string // Persistent profile; empty selects this account's default.
}

type Manager struct {
	config Config
	gate   chan struct{}
	mu     sync.Mutex

	closing     bool
	closed      bool
	cancelStart context.CancelFunc
	bundle      string
	profile     string
	lock        *os.File
	manifest    runtimeManifest
	cluster     clusterMetadata
	process     *ownedProcess
	adopted     *launchRecord
	launch      *launchRecord
	socket      string
	data        string
	dsn         string
}

// New validates names only. It creates no directories, locks, connections or processes.
func New(config Config) (*Manager, error) {
	if !filepath.IsAbs(config.BundleDir) || filepath.Base(filepath.Clean(config.BundleDir)) != "Contents" {
		return nil, ErrConfig
	}
	if config.ProfileDir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return nil, ErrConfig
		}
		config.ProfileDir = filepath.Join(base, "FFUUZZ", "profiles", "default")
	}
	if !filepath.IsAbs(config.ProfileDir) || filepath.Clean(config.ProfileDir) == string(filepath.Separator) {
		return nil, ErrConfig
	}
	config.BundleDir, config.ProfileDir = filepath.Clean(config.BundleDir), filepath.Clean(config.ProfileDir)
	return &Manager{config: config, gate: make(chan struct{}, 1)}, nil
}

func (m *Manager) enter(ctx context.Context) error {
	select {
	case m.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Startup cancellation cancels observation/preparation, never a running postmaster.
func (m *Manager) Start(ctx context.Context) (string, error) {
	if err := m.enter(ctx); err != nil {
		return "", err
	}
	defer func() { <-m.gate }()
	m.mu.Lock()
	if m.closing || m.closed {
		m.mu.Unlock()
		return "", ErrClosed
	}
	start, cancel := context.WithCancel(ctx)
	m.cancelStart = cancel
	m.mu.Unlock()
	defer func() {
		cancel()
		m.mu.Lock()
		m.cancelStart = nil
		m.mu.Unlock()
	}()
	if err := validateApplicationEnvironment(); err != nil {
		return "", err
	}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" || os.Geteuid() == 0 {
		return "", ErrUnsupported
	}
	if m.dsn != "" {
		if m.process != nil && m.process.exited() {
			return "", ErrUnavailable
		}
		if err := m.verifyServer(start, m.cluster, m.data, m.socket, m.launch); err != nil {
			return "", err
		}
		return m.dsn, nil
	}
	if m.process != nil || m.adopted != nil {
		return "", ErrUnavailable
	}
	var err error
	m.bundle, m.manifest, err = verifyRuntime(start, m.config.BundleDir)
	if err != nil {
		return "", err
	}
	if err := verifyProgramVersions(start, m.bundle, m.manifest); err != nil {
		return "", err
	}
	if m.lock == nil {
		m.profile, err = privateProfile(m.config.ProfileDir)
		if err != nil {
			return "", err
		}
		m.lock, err = lockProfile(m.profile)
		if err != nil {
			return "", err
		}
	}
	if err := start.Err(); err != nil {
		return "", err
	}
	if err := m.prepareCluster(start); err != nil {
		return "", err
	}
	m.data = filepath.Join(m.profile, "cluster", "pgdata")
	if err := m.recoverServer(start); err != nil {
		return "", err
	}
	if m.adopted == nil {
		if err := m.startServer(start, m.cluster, m.data, filepath.Join(m.profile, "cluster")); err != nil {
			return "", err
		}
	}
	m.dsn = applicationDSN(m.cluster, m.socket)
	return m.dsn, nil
}

// Close is the only cancellation path that signals the owned process.
// A timed-out Close keeps ownership and can be retried with a fresh context.
func (m *Manager) Close(ctx context.Context) error {
	m.mu.Lock()
	m.closing = true
	if m.cancelStart != nil {
		m.cancelStart()
	}
	m.mu.Unlock()
	if err := m.enter(ctx); err != nil {
		return err
	}
	defer func() { <-m.gate }()
	if m.closed {
		return nil
	}
	if err := m.stopProcess(ctx); err != nil {
		return err
	}
	if m.adopted != nil {
		if err := m.stopAdopted(ctx); err != nil {
			return err
		}
	}
	if err := m.clearLaunch(); err != nil {
		return err
	}
	if m.lock != nil {
		if err := unlockProfile(m.lock); err != nil {
			return err
		}
		m.lock = nil
	}
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.dsn = ""
	return nil
}

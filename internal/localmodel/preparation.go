package localmodel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Setup survives HTTP observation cancellation; explicit Cancel or app shutdown
// cancels the owned work. Repeated clicks cannot create another downloader.
func (m *Manager) Setup(req SetupRequest) (Status, error) {
	if req.ModelID != m.model.ID || req.Download == (req.ExistingPath != "") || len(req.ExistingPath) > 4096 {
		return m.Status(), ErrIntegrity
	}
	if !m.supported {
		return m.Status(), ErrUnsupported
	}
	m.mu.Lock()
	if m.closed || m.process != nil || m.status.ActiveRequests != 0 {
		m.mu.Unlock()
		return m.Status(), ErrBusy
	}
	select {
	case m.gate <- struct{}{}:
	default:
		m.mu.Unlock()
		return m.Status(), ErrBusy
	}
	ctx, cancel := context.WithTimeout(m.ctx, 6*time.Hour)
	m.jobCancel = cancel
	m.wg.Add(1)
	m.status.State = "preparing"
	m.status.ErrorCode = ""
	m.status.CompletedBytes = 0
	m.status.TotalBytes = 0
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		defer cancel()
		defer func() { m.mu.Lock(); m.jobCancel = nil; <-m.gate; m.mu.Unlock() }()
		err := m.prepare(ctx, req)
		if err != nil {
			m.mu.Lock()
			m.status.State = "error"
			m.status.ErrorCode = "PREPARATION_FAILED"
			if errors.Is(err, ErrIntegrity) {
				m.status.ErrorCode = "CHECKSUM_MISMATCH"
			}
			if errors.Is(err, ErrCachePermission) {
				m.status.ErrorCode = "CACHE_NOT_PRIVATE"
			}
			if ctx.Err() != nil {
				m.status.State = "cancelled"
				m.status.ErrorCode = ""
			}
			m.mu.Unlock()
		} else {
			m.mu.Lock()
			m.status.ModelAvailable = true
			m.status.State = "stopped"
			m.status.ErrorCode = ""
			m.status.CompletedBytes = 0
			m.status.TotalBytes = 0
			m.mu.Unlock()
		}
	}()
	return m.Status(), nil
}

func (m *Manager) prepare(ctx context.Context, req SetupRequest) error {
	if err := os.MkdirAll(m.root, 0700); err != nil {
		return err
	}
	if err := m.privateRoot(); err != nil {
		return err
	}
	// The process lock is released by the OS after a crash; another application
	// instance cannot overwrite partial downloads or a runtime being installed.
	unlock, err := assetLock(filepath.Join(m.root, "assets.lock"))
	if err != nil {
		return err
	}
	defer unlock()
	path := req.ExistingPath
	if req.Download {
		path = filepath.Join(m.root, m.model.Filename)
		m.set("downloading_model", 0, m.model.Bytes)
		if err := download(ctx, path, m.model.Artifact, func(n int64) { m.set("downloading_model", n, m.model.Bytes) }); err != nil {
			return err
		}
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	m.set("verifying_model", 0, m.model.Bytes)
	if err := Verify(ctx, path, m.model.Artifact, func(n int64) { m.set("verifying_model", n, m.model.Bytes) }); err != nil {
		return err
	}
	if err := m.installRuntime(ctx); err != nil {
		return err
	}
	return writeJSON(m.registrationPath(), registration{ModelID: m.model.ID, Path: path})
}

func (m *Manager) registrationPath() string {
	if m.model.ID == EmbeddingModelID {
		return filepath.Join(m.root, "embedding-model.json")
	}
	return filepath.Join(m.root, "model.json")
}

func (m *Manager) readRegistration(ctx context.Context) (registration, error) {
	var r registration
	data, err := readRegular(ctx, m.registrationPath(), 8<<10)
	if err != nil {
		return r, err
	}
	if json.Unmarshal(data, &r) != nil || r.ModelID != m.model.ID || !filepath.IsAbs(r.Path) || len(r.Path) > 4096 {
		return r, ErrIntegrity
	}
	return r, nil
}

func (m *Manager) runtimeDir() string { return filepath.Join(m.root, RuntimeVersion) }

func (m *Manager) privateRoot() error {
	info, err := os.Lstat(m.root)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return ErrCachePermission
	}
	return nil
}

func runtimeFiles(ctx context.Context, root string) (map[string]string, error) {
	result := map[string]string{}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	info, err := os.Lstat(root)
	if err != nil {
		return result, err
	}
	if !info.IsDir() {
		return result, ErrIntegrity
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return result, err
	}
	var total int64
	entries := 0
	err = filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err != nil {
			return err
		}
		entries++
		if entries > 4096 {
			return ErrIntegrity
		}
		if e.IsDir() {
			return nil
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if e.Type()&os.ModeSymlink != 0 {
			target, err := filepath.EvalSymlinks(path)
			if err != nil || !within(root, target) {
				return ErrIntegrity
			}
		}
		f, err := openRegular(path, (512<<20)-total)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		h := sha256.New()
		n, err := copyBounded(ctx, h, f, (512<<20)-total)
		if err != nil {
			return err
		}
		total += n
		result[name] = hex.EncodeToString(h.Sum(nil))
		return nil
	})
	return result, err
}

func (m *Manager) verifyRuntime(ctx context.Context) error {
	data, err := readRegular(ctx, filepath.Join(m.root, "runtime-files.json"), 128<<10)
	if err != nil {
		return err
	}
	var expected map[string]string
	if json.Unmarshal(data, &expected) != nil || len(expected) == 0 {
		return ErrIntegrity
	}
	actual, err := runtimeFiles(ctx, m.runtimeDir())
	if err != nil {
		return err
	}
	if len(actual) != len(expected) {
		return ErrIntegrity
	}
	for name, digest := range expected {
		if actual[name] != digest {
			return ErrIntegrity
		}
	}
	return nil
}

func (m *Manager) installRuntime(ctx context.Context) error {
	if m.verifyRuntime(ctx) == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	archive := filepath.Join(m.root, "llama-"+RuntimeVersion+".tar.gz")
	m.set("downloading_runtime", 0, m.runtimeAsset.Bytes)
	if err := download(ctx, archive, m.runtimeAsset, func(n int64) { m.set("downloading_runtime", n, m.runtimeAsset.Bytes) }); err != nil {
		return err
	}
	m.set("installing_runtime", 0, 0)
	stage, err := os.MkdirTemp(m.root, ".runtime-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	if err := extractRuntime(ctx, archive, stage); err != nil {
		return err
	}
	content := filepath.Join(stage, "llama-"+RuntimeVersion)
	if info, err := os.Stat(filepath.Join(content, "llama-server")); err != nil || !info.Mode().IsRegular() {
		return ErrIntegrity
	}
	hashes, err := runtimeFiles(ctx, content)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(m.runtimeDir()); err != nil {
		return err
	}
	if err := os.Rename(content, m.runtimeDir()); err != nil {
		return err
	}
	return writeJSON(filepath.Join(m.root, "runtime-files.json"), hashes)
}

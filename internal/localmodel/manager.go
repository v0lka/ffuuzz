package localmodel

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var ErrBusy = &runtimeFailure{code: "LOCAL_MODEL_BUSY", cause: errors.New("local model is busy")}
var ErrUnavailable = errors.New("prepare the reviewed local model in Settings first")
var ErrUnsupported = &runtimeFailure{code: "UNSUPPORTED_PLATFORM", cause: errors.New("managed local inference currently supports macOS Apple Silicon")}
var ErrCachePermission = errors.New("local engine cache must be private to this account")

type SetupRequest struct {
	ModelID      string `json:"model_id"`
	Download     bool   `json:"download"`
	ExistingPath string `json:"existing_path,omitempty"`
}

type Status struct {
	Supported      bool    `json:"supported"`
	Models         []Model `json:"models"`
	RuntimeVersion string  `json:"runtime_version"`
	State          string  `json:"state"`
	CompletedBytes int64   `json:"completed_bytes"`
	TotalBytes     int64   `json:"total_bytes"`
	ErrorCode      string  `json:"error_code"`
	ModelAvailable bool    `json:"model_available"`
	ActiveRequests int     `json:"active_requests"`
}

type registration struct {
	ModelID string `json:"model_id"`
	Path    string `json:"path"`
}

// Manager owns only its own subprocess. It never starts/stops an external server.
// One gate serializes setup/start/unload, independently of short status reads.
type Manager struct {
	root          string
	mu            sync.Mutex
	gate          chan struct{}
	ctx           context.Context
	cancel        context.CancelFunc
	wg            sync.WaitGroup
	closed        bool
	status        Status
	jobCancel     context.CancelFunc
	process       *exec.Cmd
	workerCommand func() (*exec.Cmd, io.WriteCloser, error)
	control       io.WriteCloser
	exited        chan struct{}
	endpoint, key string
	socket        string
	model         Model
	runtimeAsset  Artifact
	supported     bool
}

func New(root string) *Manager {
	return newManager(root, Catalog()[0])
}

// NewEmbedding shares the verified runtime assets with the chat model.
func NewEmbedding(root string) *Manager {
	return newManager(root, EmbeddingModel())
}

func newManager(root string, model Model) *Manager {
	if absolute, err := filepath.Abs(root); err == nil {
		root = absolute
	}
	ctx, cancel := context.WithCancel(context.Background())
	asset, supported := runtimeArtifact()
	m := &Manager{root: root, ctx: ctx, cancel: cancel, gate: make(chan struct{}, 1), model: model, runtimeAsset: asset, supported: supported, workerCommand: newWorkerCommand}
	m.status = Status{Supported: supported, RuntimeVersion: RuntimeVersion, State: "not_prepared"}
	if reg, err := m.readRegistration(context.Background()); err == nil {
		if info, err := os.Stat(reg.Path); err == nil && info.Mode().IsRegular() && info.Size() == m.model.Bytes {
			m.status.ModelAvailable = true
			m.status.State = "stopped"
		}
	}
	return m
}

// HasActiveWork observes accepted setup, load, unload and provider exchanges.
// A loaded idle process is not active work. This observation never grants admission.
func (m *Manager) HasActiveWork() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.gate) > 0 || m.status.ActiveRequests > 0
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.status
	s.Models = []Model{m.model}
	return s
}

// Prepared reports registration status without starting or hashing assets.
func (m *Manager) Prepared() bool {
	return m.CheckPrepared() == nil
}

// CheckPrepared reads preparation state without file I/O or starting an engine.
// Actual asset verification remains part of Ready before a model is loaded.
func (m *Manager) CheckPrepared() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrUnavailable
	}
	if !m.supported {
		return ErrUnsupported
	}
	if !m.status.ModelAvailable {
		return &runtimeFailure{code: "MODEL_NOT_PREPARED", cause: ErrUnavailable}
	}
	return nil
}

func (m *Manager) set(state string, done, total int64) {
	m.mu.Lock()
	m.status.State = state
	m.status.CompletedBytes = done
	m.status.TotalBytes = total
	m.status.ErrorCode = ""
	m.mu.Unlock()
}

func (m *Manager) Cancel() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.jobCancel != nil {
		m.jobCancel()
	}
}

// Connection is frozen at composition time; this allocates no inference process.
func (m *Manager) Connection() (endpoint, key string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.endpoint != "" {
		return m.endpoint, m.key, nil
	}
	// This virtual origin is routed only through DialContext, never through TCP.
	m.key = rand.Text()
	m.endpoint = "http://127.0.0.1/v1"
	return m.endpoint, m.key, nil
}

// DialContext binds HTTP to the private socket of this manager's owned worker.
// No bearer key or evidence is sent to an independently claimed loopback port.
func (m *Manager) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if network != "tcp" || address != "127.0.0.1:80" {
		return nil, ErrUnavailable
	}
	m.mu.Lock()
	socket, closed := m.socket, m.closed
	m.mu.Unlock()
	if socket == "" || closed {
		return nil, ErrUnavailable
	}
	dialer := net.Dialer{Timeout: time.Second, KeepAlive: 30 * time.Second}
	return dialer.DialContext(ctx, "unix", socket)
}

// Ready performs no downloads. Missing preparation is an actionable settings error.
// Cancellation during loading terminates this exact child, never another server.
func (m *Manager) Ready(ctx context.Context) error {
	select {
	case m.gate <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	case <-m.ctx.Done():
		return ErrUnavailable
	}
	defer func() { <-m.gate }()
	m.mu.Lock()
	closed := m.closed
	running := m.process != nil
	state := m.status.State
	if !closed {
		m.wg.Add(1)
	}
	workCtx, workCancel := context.WithCancel(ctx)
	if !closed {
		m.jobCancel = workCancel
	}
	m.mu.Unlock()
	defer workCancel()
	if closed {
		return ErrUnavailable
	}
	defer m.wg.Done()
	defer func() { m.mu.Lock(); m.jobCancel = nil; m.mu.Unlock() }()
	ctx = workCtx
	if running && state == "ready" {
		return nil
	}
	if !m.supported {
		return ErrUnsupported
	}
	if _, _, err := m.Connection(); err != nil {
		return ErrUnavailable
	}
	if err := m.privateRoot(); err != nil {
		if errors.Is(err, ErrCachePermission) {
			return m.readinessFailure("CACHE_NOT_PRIVATE", ErrUnavailable)
		}
		return ErrUnavailable
	}
	reg, err := m.readRegistration(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &runtimeFailure{code: "MODEL_NOT_PREPARED", cause: ErrUnavailable}
	}
	m.set("verifying_model", 0, m.model.Bytes)
	if err := Verify(ctx, reg.Path, m.model.Artifact, func(n int64) { m.set("verifying_model", n, m.model.Bytes) }); err != nil {
		if ctx.Err() != nil {
			m.set("cancelled", 0, 0)
			return ctx.Err()
		}
		return m.readinessFailure("CHECKSUM_MISMATCH", ErrIntegrity)
	}
	if err := m.verifyRuntime(ctx); err != nil {
		if ctx.Err() != nil {
			m.set("cancelled", 0, 0)
			return ctx.Err()
		}
		return m.readinessFailure("RUNTIME_INTEGRITY_FAILED", ErrUnavailable)
	}
	work, err := os.MkdirTemp(m.root, ".process-*")
	if err != nil {
		return m.readinessFailure("ENGINE_START_FAILED", ErrUnavailable)
	}
	// macOS bounds Unix socket paths to 104 bytes. Keep the socket in a
	// short, private directory even when the configured asset cache is deep.
	socketDir, err := os.MkdirTemp("/tmp", ".ffuuzz-model-*")
	if err != nil {
		_ = os.RemoveAll(work)
		return m.readinessFailure("ENGINE_START_FAILED", ErrUnavailable)
	}
	socket := filepath.Join(socketDir, "engine.sock")
	workOwned := true
	defer func() {
		if workOwned {
			_ = os.RemoveAll(work)
			_ = os.RemoveAll(socketDir)
		}
	}()
	keyFile := filepath.Join(work, "key")
	if err = os.WriteFile(keyFile, []byte(m.key), 0600); err != nil {
		return m.readinessFailure("ENGINE_START_FAILED", ErrUnavailable)
	}
	command, control, launchErr := m.workerCommand()
	if launchErr != nil {
		return m.readinessFailure("ENGINE_START_FAILED", ErrUnavailable)
	}
	engineArgs := []string{"-m", reg.Path, "--alias", m.model.ID, "--host", socket, "-np", "1", "--api-key-file", keyFile, "--offline", "--no-webui", "--no-agent", "--no-ui-mcp-proxy", "--no-slots", "--no-context-shift", "--cache-ram", "0", "--fit", "off"}
	// Embeddings use the reviewed pooling mode and bounded CPU resources.
	if m.model.ID == EmbeddingModelID {
		engineArgs = append(engineArgs, "--embedding", "--pooling", "last", "-c", "9216", "-ub", "9216", "-ngl", "0", "-t", "4")
	} else {
		engineArgs = append(engineArgs, "-c", "16384", "-n", "2048", "--jinja", "--no-skip-chat-parsing", "-ngl", "99", "--reasoning", "off", "--chat-template-kwargs", `{"enable_thinking":false}`)
	}
	command.Dir = work
	command.Env = cleanEnvironment(work)
	command.Stdout = io.Discard
	command.Stderr = io.Discard
	m.set("loading", 0, 0)
	if err = command.Start(); err != nil {
		_ = control.Close()
		return m.readinessFailure("ENGINE_START_FAILED", ErrUnavailable)
	}
	if err = json.NewEncoder(control).Encode(workerRequest{Args: engineArgs, Dir: work, SocketDir: socketDir}); err != nil {
		_ = control.Close()
		_ = command.Wait()
		return m.readinessFailure("ENGINE_START_FAILED", ErrUnavailable)
	}
	done := make(chan struct{})
	m.mu.Lock()
	m.process = command
	m.socket = socket
	m.control = control
	m.exited = done
	m.wg.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		_ = command.Wait()
		_ = control.Close()
		_ = os.RemoveAll(work)
		_ = os.RemoveAll(socketDir)
		m.mu.Lock()
		if m.process == command {
			m.process = nil
			m.socket = ""
			m.control = nil
			if m.status.State == "ready" || m.status.State == "loading" {
				m.status.State = "error"
				m.status.ErrorCode = "ENGINE_EXITED"
			}
		}
		m.mu.Unlock()
		close(done)
	}()
	// The process waiter and crash worker own cleanup after launch.
	workOwned = false
	loadCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	transport := &http.Transport{DialContext: m.DialContext}
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for {
		request, _ := http.NewRequestWithContext(loadCtx, http.MethodGet, m.endpoint[:len(m.endpoint)-3]+"/props", nil)
		request.Header.Set("Authorization", "Bearer "+m.key)
		response, probeErr := client.Do(request)
		if probeErr == nil {
			body, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
			_ = response.Body.Close()
			var props struct {
				ModelAlias string `json:"model_alias"`
				Build      string `json:"build_info"`
			}
			if response.StatusCode == 200 && json.Unmarshal(body, &props) == nil && props.ModelAlias == m.model.ID && strings.HasPrefix(props.Build, "b11669-620d2225") {
				m.mu.Lock()
				if m.process == command && !m.closed {
					m.status.State = "ready"
					m.status.ErrorCode = ""
					m.mu.Unlock()
					return nil
				}
				m.mu.Unlock()
			}
		}
		select {
		case <-done:
			return m.readinessFailure("ENGINE_EXITED", ErrUnavailable)
		case <-loadCtx.Done():
			_ = control.Close()
			<-done
			m.failed("ENGINE_LOAD_CANCELLED")
			return loadCtx.Err()
		case <-m.ctx.Done():
			_ = control.Close()
			<-done
			return ErrUnavailable
		case <-ticker.C:
		}
	}
}

func (m *Manager) failed(code string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status.State = "error"
	m.status.ErrorCode = code
}

func (m *Manager) Unload() error {
	select {
	case m.gate <- struct{}{}:
	default:
		return ErrBusy
	}
	defer func() { <-m.gate }()
	m.mu.Lock()
	if m.status.ActiveRequests != 0 {
		m.mu.Unlock()
		return ErrBusy
	}
	process, done, control := m.process, m.exited, m.control
	m.status.State = "unloading"
	m.mu.Unlock()
	if process != nil {
		_ = control.Close()
		<-done
	}
	m.set("stopped", 0, 0)
	return nil
}

// Wrap counts the whole bounded provider exchange. Unload cannot cut another
// task's request; cancelling one task never shuts down the shared model.
func (m *Manager) Wrap(base http.RoundTripper) http.RoundTripper { return managedTransport{m, base} }

type managedTransport struct {
	m    *Manager
	base http.RoundTripper
}

func (t managedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.m.mu.Lock()
	if t.m.closed || t.m.process == nil || t.m.status.State != "ready" {
		t.m.mu.Unlock()
		return nil, ErrUnavailable
	}
	t.m.status.ActiveRequests++
	t.m.mu.Unlock()
	defer func() { t.m.mu.Lock(); t.m.status.ActiveRequests--; t.m.mu.Unlock() }()
	return t.base.RoundTrip(r)
}

func (m *Manager) BeginShutdown() {
	m.mu.Lock()
	m.closed = true
	m.cancel()
	if m.jobCancel != nil {
		m.jobCancel()
	}
	m.mu.Unlock()
}
func (m *Manager) Close(ctx context.Context) error {
	m.BeginShutdown()
	m.mu.Lock()
	control := m.control
	m.mu.Unlock()
	if control != nil {
		_ = control.Close()
	}
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

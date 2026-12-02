package localmodel

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func awaitActivitySignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatal("synthetic lifecycle did not reach its controlled boundary")
	}
}

func TestHasActiveWorkObservesOwnershipWithoutStatusEffects(t *testing.T) {
	root := filepath.Join(t.TempDir(), "absent-cache")
	m := New(root)
	t.Cleanup(m.BeginShutdown)
	for _, state := range []string{"not_prepared", "stopped", "ready", "error", "cancelled", "verifying_model", "loading", "unloading"} {
		m.mu.Lock()
		m.status.State = state
		m.mu.Unlock()
		before := m.Status()
		if m.HasActiveWork() {
			t.Fatalf("presentation state %q without owned work reported busy", state)
		}
		after := m.Status()
		if before.State != after.State || before.ErrorCode != after.ErrorCode || before.ActiveRequests != after.ActiveRequests {
			t.Fatal("activity observation changed status")
		}
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("activity observation created the absent cache", err)
	}
}

// The server supplies headers only, never model bytes. Accepted setup must stay
// observable after its caller returns, and Cancel must release actual ownership.
func TestHasActiveWorkTracksAcceptedSetupUntilCancelled(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()
	m := New(filepath.Join(t.TempDir(), "private-cache"))
	defer m.Cancel()
	t.Cleanup(m.BeginShutdown)
	m.supported = true
	m.model.Artifact = asset([]byte("synthetic asset that is never transferred"))
	m.model.URL = server.URL
	if _, err := m.Setup(SetupRequest{ModelID: m.model.ID, Download: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatalf("accepted setup did not reach synthetic HTTP: %+v", m.Status())
	}
	if !m.HasActiveWork() {
		t.Fatal("accepted asynchronous setup was reported idle")
	}
	m.Cancel()
	awaitSetup(t, m)
	if m.HasActiveWork() || m.Status().State != "cancelled" {
		t.Fatal("cancelled setup did not release activity", m.Status())
	}
}

// Existing fixture bytes and a controlled worker-construction boundary exercise
// real Ready and its cancellation/temporary-directory cleanup without a process.
func TestHasActiveWorkRetainsReadinessThroughCancellationCleanup(t *testing.T) {
	m := fixtureManager(t)
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	m.workerCommand = func() (*exec.Cmd, io.WriteCloser, error) {
		close(entered)
		<-release
		return nil, nil, errors.New("synthetic worker construction stopped")
	}
	done := make(chan error, 1)
	go func() { done <- m.Ready(context.Background()) }()
	awaitActivitySignal(t, entered)
	if !m.HasActiveWork() {
		t.Fatal("owned Ready was reported idle")
	}
	m.Cancel()
	if !m.HasActiveWork() {
		t.Fatal("cancellation released activity before Ready returned")
	}
	unblock()
	select {
	case err := <-done:
		if !errors.Is(err, ErrUnavailable) {
			t.Fatal("controlled worker construction unexpectedly succeeded", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Ready did not return after its controlled boundary released")
	}
	if m.HasActiveWork() {
		t.Fatal("finished Ready retained activity")
	}
	entries, err := os.ReadDir(m.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".process-") {
			t.Fatal("Ready returned before removing its temporary work directory")
		}
	}
}

func TestHasActiveWorkTracksProviderUntilTransportReturns(t *testing.T) {
	m := New(t.TempDir())
	t.Cleanup(m.BeginShutdown)
	// A process identity admits the wrapper; no executable or socket is used.
	m.process, m.status.State = &exec.Cmd{}, "ready"
	if m.HasActiveWork() {
		t.Fatal("loaded idle process was reported busy")
	}
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	round := m.Wrap(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-r.Context().Done()
		<-release
		return nil, r.Context().Err()
	}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1/unused", nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := round.RoundTrip(request); done <- err }()
	awaitActivitySignal(t, started)
	m.mu.Lock()
	m.status.State = "error"
	m.mu.Unlock()
	if !m.HasActiveWork() {
		t.Fatal("provider work disappeared when process status changed")
	}
	cancel()
	if !m.HasActiveWork() {
		t.Fatal("request cancellation released activity before transport returned")
	}
	unblock()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("controlled transport did not return")
	}
	if m.HasActiveWork() {
		t.Fatal("finished provider exchange retained activity")
	}
}

type activityControl struct {
	entered chan struct{}
	release <-chan struct{}
}

func (*activityControl) Write(p []byte) (int, error) { return len(p), nil }
func (c *activityControl) Close() error {
	close(c.entered)
	<-c.release
	return nil
}

func TestHasActiveWorkTracksUnloadUntilOwnedExit(t *testing.T) {
	m := New(t.TempDir())
	t.Cleanup(m.BeginShutdown)
	entered, release, exited := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	finishExit := sync.OnceFunc(func() { close(exited) })
	defer unblock()
	defer finishExit()
	m.process, m.status.State = &exec.Cmd{}, "ready"
	m.control, m.exited = &activityControl{entered: entered, release: release}, exited
	done := make(chan error, 1)
	go func() { done <- m.Unload() }()
	awaitActivitySignal(t, entered)
	if !m.HasActiveWork() {
		t.Fatal("unload control cleanup was reported idle")
	}
	unblock()
	if !m.HasActiveWork() {
		t.Fatal("unload released activity before owned process exit")
	}
	finishExit()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("unload did not observe owned exit")
	}
	if m.HasActiveWork() {
		t.Fatal("finished unload retained activity")
	}
}

func TestManagersActivityUsesBothShutdownOwners(t *testing.T) {
	if (Managers(nil)).HasActiveWork() || (Managers{}).HasActiveWork() {
		t.Fatal("empty manager collection was reported busy")
	}
	chat, embedding := New(t.TempDir()), NewEmbedding(t.TempDir())
	models := Managers{chat, embedding}
	t.Cleanup(models.BeginShutdown)
	for _, manager := range models {
		manager.gate <- struct{}{}
		if !models.HasActiveWork() {
			t.Fatal("collection omitted an owned chat or embedding lifecycle")
		}
		<-manager.gate
		if models.HasActiveWork() {
			t.Fatal("collection retained completed lifecycle activity")
		}
	}
	models.BeginShutdown()
	for _, manager := range models {
		if manager.ctx.Err() == nil {
			t.Fatal("activity collection and shutdown owners differ")
		}
	}
}

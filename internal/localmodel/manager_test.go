package localmodel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A native test child stands in for the executable, without invoking a shell,
// downloading assets, loading real weights or needing a second test binary.
func init() {
	if len(os.Args) > 2 && os.Args[1] == "__test-model-owner" {
		m := New(os.Args[2])
		m.supported = true
		m.model.Artifact = asset([]byte("reviewed fixture, never a real model"))
		_, _, err := m.Connection()
		if err != nil || m.Ready(context.Background()) != nil {
			os.Exit(1)
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"socket": m.socket})
		select {}
	}
	if len(os.Args) > 1 && os.Args[1] == WorkerCommand {
		os.Exit(RunWorker(os.Stdin))
	}
	if len(os.Args) < 3 || os.Args[1] != "-m" {
		return
	}
	values := map[string]string{}
	for i := 1; i+1 < len(os.Args); i++ {
		values[os.Args[i]] = os.Args[i+1]
	}
	key, _ := os.ReadFile(values["--api-key-file"])
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+string(key) {
			w.WriteHeader(401)
			return
		}
		if r.URL.Path == "/props" {
			_, _ = io.WriteString(w, `{"default_generation_settings":{},"build_info":"b11669-620d2225c","model_alias":"`+ModelID+`"}`)
			return
		}
		// A partial SDK response lets the composition test hold the body open
		// after headers arrive, without a real inference runtime.
		if r.URL.Path == "/v1/chat/completions" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"model":"`+ModelID+`","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"`)
			w.(http.Flusher).Flush()
			_ = os.WriteFile("response-headers-sent", nil, 0600)
			for {
				if _, err := os.Stat("release-response"); err == nil {
					_, _ = io.WriteString(w, `Advisory text."}}]}`)
					return
				}
				select {
				case <-r.Context().Done():
					return
				case <-time.After(10 * time.Millisecond):
				}
			}
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	listener, err := net.Listen("unix", values["--host"])
	if err != nil {
		os.Exit(1)
	}
	_ = http.Serve(listener, handler)
	os.Exit(0)
}

func TestOwnerCrashDoesNotLeaveEngineRunning(t *testing.T) {
	m := fixtureManager(t)
	executable, _ := os.Executable()
	owner := exec.Command(executable, "__test-model-owner", m.root)
	stdout, err := owner.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if owner.ProcessState == nil {
			_ = owner.Process.Kill()
			_ = owner.Wait()
		}
	})
	var info map[string]string
	read := make(chan error, 1)
	go func() { read <- json.NewDecoder(stdout).Decode(&info) }()
	select {
	case err := <-read:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("test owner did not start")
	}
	if err := owner.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = owner.Wait()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("unix", info["socket"], 100*time.Millisecond)
		if err != nil {
			return
		}
		_ = c.Close()
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("engine survived owner crash")
}

func asset(data []byte) Artifact {
	h := sha256.Sum256(data)
	return Artifact{Bytes: int64(len(data)), SHA256: hex.EncodeToString(h[:])}
}

func fixtureManager(t *testing.T) *Manager {
	t.Helper()
	m := New(t.TempDir())
	if err := os.Chmod(m.root, 0700); err != nil {
		t.Fatal(err)
	}
	m.supported = true
	m.status.Supported = true
	m.model = Catalog()[0]
	data := []byte("reviewed fixture, never a real model")
	m.model.Artifact = asset(data)
	model := filepath.Join(t.TempDir(), "existing.gguf")
	if err := os.WriteFile(model, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(m.runtimeDir(), 0700); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(executable)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(filepath.Join(m.runtimeDir(), "llama-server"), os.O_CREATE|os.O_WRONLY, 0700)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(out, in)
	_ = out.Close()
	if err != nil {
		t.Fatal(err)
	}
	hashes, err := runtimeFiles(context.Background(), m.runtimeDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(m.root, "runtime-files.json"), hashes); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(m.root, "model.json"), registration{ModelID: ModelID, Path: model}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := m.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return m
}

func TestConstructionAndStatusHaveNoEffects(t *testing.T) {
	root := filepath.Join(t.TempDir(), "not-created")
	m := New(root)
	defer func() { _ = m.Close(context.Background()) }()
	for i := 0; i < 5; i++ {
		if m.Status().State != "not_prepared" {
			t.Fatal("unexpected state")
		}
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("read created a cache directory")
	}
}

func TestExistingModelIsVerifiedWithoutCopyingOrMoving(t *testing.T) {
	m := fixtureManager(t)
	reg, _ := m.readRegistration(context.Background())
	original, _ := os.ReadFile(reg.Path)
	if _, err := m.Setup(SetupRequest{ModelID: ModelID, ExistingPath: reg.Path}); err != nil {
		t.Fatal(err)
	}
	awaitSetup(t, m)
	if s := m.Status(); s.State != "stopped" || !s.ModelAvailable {
		t.Fatal(s)
	}
	if _, err := os.Stat(filepath.Join(m.root, m.model.Filename)); !os.IsNotExist(err) {
		t.Fatal("existing model copied")
	}
	after, _ := os.ReadFile(reg.Path)
	if !bytes.Equal(original, after) {
		t.Fatal("original modified")
	}
	reg, _ = m.readRegistration(context.Background()) // The successful import canonicalizes symlinks.
	wrong := filepath.Join(t.TempDir(), "wrong.gguf")
	_ = os.WriteFile(wrong, bytes.Repeat([]byte("x"), len(original)), 0600)
	if _, err := m.Setup(SetupRequest{ModelID: ModelID, ExistingPath: wrong}); err != nil {
		t.Fatal(err)
	}
	awaitSetup(t, m)
	if m.Status().ErrorCode != "CHECKSUM_MISMATCH" {
		t.Fatal(m.Status())
	}
	retained, _ := m.readRegistration(context.Background())
	if retained != reg {
		t.Fatal("failed import replaced the valid registration")
	}
	if m.process != nil {
		t.Fatal("import launched a model")
	}
}

func awaitSetup(t *testing.T, m *Manager) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		running := m.jobCancel != nil
		m.mu.Unlock()
		if !running {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("setup did not settle")
}

func TestUnknownCatalogAndAmbiguousSourcesRejected(t *testing.T) {
	m := New(t.TempDir())
	defer func() { _ = m.Close(context.Background()) }()
	for _, r := range []SetupRequest{{ModelID: "other", Download: true}, {ModelID: ModelID}, {ModelID: ModelID, Download: true, ExistingPath: "/tmp/model"}} {
		if _, err := m.Setup(r); !errors.Is(err, ErrIntegrity) {
			t.Fatal("accepted unreviewed or ambiguous source", err)
		}
	}
}

func TestSharedEngineLazyStartUnloadAndRestart(t *testing.T) {
	m := fixtureManager(t)
	endpoint, key, err := m.Connection()
	if err != nil {
		t.Fatal(err)
	}
	if m.process != nil {
		t.Fatal("connection construction launched a process")
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- m.Ready(context.Background()) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	m.mu.Lock()
	pid := m.process.Process.Pid
	m.mu.Unlock()
	if m.Status().State != "ready" {
		t.Fatal(m.Status())
	}
	transport := &http.Transport{DialContext: m.DialContext}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: m.Wrap(transport)}
	request, _ := http.NewRequest("GET", endpoint+"/probe", nil)
	request.Header.Set("Authorization", "Bearer "+key)
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if err := m.Unload(); err != nil {
		t.Fatal(err)
	}
	if m.Status().State != "stopped" {
		t.Fatal(m.Status())
	}
	if err := m.Ready(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	same := m.process.Process.Pid == pid
	m.mu.Unlock()
	if same {
		t.Fatal("did not restart owned engine")
	}
	// The frozen client pool must follow the new private socket after reload.
	response, err = client.Do(request.Clone(context.Background()))
	if err != nil {
		t.Fatal("reloaded engine was unreachable through the existing client", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatal("reloaded engine rejected the existing connection", response.StatusCode)
	}
}

func TestUnloadCannotRaceActiveTransport(t *testing.T) {
	m := fixtureManager(t)
	if err := m.Ready(context.Background()); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan struct{})
	round := m.Wrap(roundTripFunc(func(*http.Request) (*http.Response, error) {
		close(started)
		<-release
		return nil, errors.New("fixture error")
	}))
	go func() {
		defer close(done)
		r, _ := http.NewRequest("GET", "http://127.0.0.1/", nil)
		_, _ = round.RoundTrip(r)
	}()
	<-started
	if !errors.Is(m.Unload(), ErrBusy) {
		t.Fatal("unloaded another task's active request")
	}
	close(release)
	<-done
	if err := m.Unload(); err != nil {
		t.Fatal(err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMissingOrChangedWeightsNeverLaunch(t *testing.T) {
	m := fixtureManager(t)
	reg, _ := m.readRegistration(context.Background())
	_ = os.WriteFile(reg.Path, []byte("modified"), 0600)
	if !errors.Is(m.Ready(context.Background()), ErrIntegrity) {
		t.Fatal("changed model accepted")
	}
	if m.process != nil {
		t.Fatal("unverified file launched")
	}
	_ = os.Remove(filepath.Join(m.root, "model.json"))
	if !errors.Is(m.Ready(context.Background()), ErrUnavailable) {
		t.Fatal("missing registration accepted")
	}
}

func TestChangedRuntimeNeverLaunches(t *testing.T) {
	m := fixtureManager(t)
	_ = os.WriteFile(filepath.Join(m.runtimeDir(), "injected"), []byte("extra"), 0600)
	if !errors.Is(m.Ready(context.Background()), ErrUnavailable) || m.process != nil {
		t.Fatal("modified runtime accepted")
	}
}

func TestSharedWritableCacheIsRejected(t *testing.T) {
	m := fixtureManager(t)
	if err := os.Chmod(m.root, 0777); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(m.root, 0700) })
	if !errors.Is(m.Ready(context.Background()), ErrUnavailable) || m.process != nil {
		t.Fatal("untrusted writable runtime cache accepted")
	}
}

func TestShutdownFencesFurtherPreparation(t *testing.T) {
	m := fixtureManager(t)
	m.BeginShutdown()
	if err := m.Ready(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if _, err := m.Setup(SetupRequest{ModelID: ModelID, Download: true}); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
}

func TestVerifiedResumableDownload(t *testing.T) {
	data := []byte("reviewed downloadable bytes")
	var count atomic.Int64
	idleClosed := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if r.Header.Get("Range") != "bytes=4-" {
			t.Error("missing resume")
		}
		w.Header().Set("Content-Range", "bytes 4-26/27")
		w.WriteHeader(206)
		_, _ = w.Write(data[4:])
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			select {
			case idleClosed <- struct{}{}:
			default:
			}
		}
	}
	server.Start()
	defer server.Close()
	a := asset(data)
	a.URL = server.URL
	destination := filepath.Join(t.TempDir(), "model")
	_ = os.WriteFile(destination+".partial", data[:4], 0600)
	if err := download(context.Background(), destination, a, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-idleClosed:
	case <-time.After(3 * time.Second):
		t.Fatal("download returned without releasing its idle connection")
	}
	if err := download(context.Background(), destination, a, nil); err != nil || count.Load() != 1 {
		t.Fatal("redownloaded matching asset", err)
	}
}

func TestCorruptDownloadIsNotPublished(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "bad") }))
	defer server.Close()
	a := asset([]byte("yes"))
	a.URL = server.URL
	destination := filepath.Join(t.TempDir(), "model")
	if !errors.Is(download(context.Background(), destination, a, nil), ErrIntegrity) {
		t.Fatal("corrupt download accepted")
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatal("unverified final file published")
	}
}

func TestCancelledVerificationDoesNotProceed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model")
	data := []byte("reviewed")
	_ = os.WriteFile(path, data, 0600)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if !errors.Is(Verify(ctx, path, asset(data), nil), context.Canceled) {
		t.Fatal("cancelled hash continued")
	}
}

func TestArchiveRejectsEscapingPathsAndLinks(t *testing.T) {
	for _, h := range []*tar.Header{{Name: "../escape", Mode: 0600, Size: 1, Typeflag: tar.TypeReg}, {Name: "link", Linkname: "../../outside", Typeflag: tar.TypeSymlink}, {Name: "/absolute", Typeflag: tar.TypeReg}} {
		t.Run(strings.ReplaceAll(h.Name, "/", "_"), func(t *testing.T) {
			var b bytes.Buffer
			gz := gzip.NewWriter(&b)
			tw := tar.NewWriter(gz)
			if err := tw.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
			if h.Size > 0 {
				_, _ = tw.Write([]byte("x"))
			}
			_ = tw.Close()
			_ = gz.Close()
			path := filepath.Join(t.TempDir(), "runtime.tar.gz")
			_ = os.WriteFile(path, b.Bytes(), 0600)
			if !errors.Is(extractRuntime(context.Background(), path, t.TempDir()), ErrIntegrity) {
				t.Fatal("escaping archive accepted")
			}
		})
	}
}

func TestRegistrationIsPrivate(t *testing.T) {
	m := fixtureManager(t)
	s, err := os.Stat(filepath.Join(m.root, "model.json"))
	if err != nil || s.Mode().Perm() != 0600 {
		t.Fatal("registration permissions", err)
	}
	data, _ := json.Marshal(m.Status())
	if bytes.Contains(data, []byte(m.root)) || bytes.Contains(data, []byte("Bearer")) {
		t.Fatal("private paths or credentials in status")
	}
}

// A listener claiming the virtual origin must never receive even a readiness
// bearer key. The owned server is reached only through its private Unix socket.
func TestManagedReadinessNeverUsesForeignTCPListener(t *testing.T) {
	m := fixtureManager(t)
	var received atomic.Int64
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		_, _ = io.WriteString(w, `{"build_info":"b11669-620d2225c","model_alias":"`+ModelID+`"}`)
	}))
	defer foreign.Close()
	_, _, _ = m.Connection()
	m.endpoint = foreign.URL + "/v1"
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if err := m.Ready(ctx); err == nil {
		t.Fatal("foreign listener accepted as the managed engine")
	}
	if received.Load() != 0 {
		t.Fatal("managed credentials reached a TCP listener")
	}
	m.endpoint = "http://127.0.0.1/v1"
	if err := m.Ready(context.Background()); err != nil {
		t.Fatal("owned socket did not recover", err)
	}
	m.mu.Lock()
	socket := m.socket
	m.mu.Unlock()
	info, err := os.Stat(filepath.Dir(socket))
	if err != nil || info.Mode().Perm() != 0700 || len(socket) >= 104 {
		t.Fatal("socket directory is not private or exceeds macOS path capacity", err)
	}
}

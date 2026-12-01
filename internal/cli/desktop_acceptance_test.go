package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/controlapi"
	"ffuuzz/internal/localdb"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
)

// This gate uses a packaged backend and only a newly created private profile.
func TestLivePackagedDesktopBackend(t *testing.T) {
	contents := os.Getenv("FFUUZZ_DESKTOP_TEST_CONTENTS")
	if contents == "" {
		if os.Getenv("FFUUZZ_REQUIRE_DESKTOP_TESTS") == "1" {
			t.Fatal("FFUUZZ_DESKTOP_TEST_CONTENTS is required")
		}
		t.Skip("an explicitly packaged macOS arm64 Contents directory is required")
	}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Fatal("packaged desktop acceptance requires macOS arm64")
	}
	if !filepath.IsAbs(contents) || filepath.Base(filepath.Clean(contents)) != "Contents" {
		t.Fatal("FFUUZZ_DESKTOP_TEST_CONTENTS must be an absolute Contents directory")
	}
	contents, err := filepath.EvalSymlinks(contents)
	if err != nil {
		t.Fatal("packaged Contents directory is unavailable")
	}
	for _, name := range []string{"MacOS/ffuuzz-core", "MacOS/pg/pg_ctl"} {
		info, err := os.Stat(filepath.Join(contents, name))
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			t.Fatal("required packaged executable is unavailable", name)
		}
	}

	entered, release := make(chan struct{}), make(chan struct{})
	markEntered := sync.OnceFunc(func() { close(entered) })
	unblock := sync.OnceFunc(func() { close(release) })
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		markEntered()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"result":"desktop acceptance"}`)
	}))
	// The backend fixture is registered later, so it stops before this target.
	t.Cleanup(func() { unblock(); target.Close() })
	f := newDesktopAcceptanceFixture(t, contents)
	first := f.start(t, false)
	first.ready(t)
	first.checkAccessAndSPA(t)
	first.checkBrowserCaptureReads(t)
	first.activity(t, false)
	ca := f.caIdentity(t)

	targetURL, _ := url.Parse(target.URL)
	port, _ := strconv.Atoi(targetURL.Port())
	seedID := uuid.NewString()
	seed := model.RecordingSession{ID: seedID, SchemaVersion: 1, Kind: model.RecordingIndependent,
		CreatedAt: time.Now().UTC(), EntryCount: 1,
		Target: model.TargetInfo{Scheme: "http", Host: "127.0.0.1", Port: port, Path: "/desktop"},
		Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now().UTC(), DurationMs: 1,
			Request:  model.RequestData{Method: "GET", Path: "/desktop", Query: "sample=1"},
			Response: model.ResponseData{Status: 200, Headers: map[string][]string{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"result":"seed"}`))}}}}
	var imported operations.ImportResult
	first.request(t, http.MethodPost, "/api/v1/recordings/import", map[string]any{"sessions": []model.RecordingSession{seed}}, "", http.StatusCreated, &imported)
	if imported.Imported != 1 || imported.Failed != 0 || len(imported.SessionIDs) != 1 || imported.SessionIDs[0] != seedID {
		t.Fatal("packaged backend did not import the benign recording")
	}

	second := f.start(t, true)
	second.rejected(t)
	first.request(t, http.MethodGet, "/healthz", nil, "", http.StatusOK, nil)
	first.recording(t, seedID)
	first.shutdown(t)
	f.requirePGStopped(t)
	first.assertPrivateLog(t)

	restarted := f.start(t, false)
	restarted.ready(t)
	restarted.checkBrowserCaptureReads(t)
	if restarted.token == first.token {
		t.Fatal("desktop restart reused the private API token")
	}
	restarted.recording(t, seedID)
	if f.caIdentity(t) != ca {
		t.Fatal("desktop restart replaced the profile CA")
	}
	restarted.activity(t, false)

	config := model.CampaignConfig{Target: model.TargetURL{BaseURL: target.URL},
		Limits:    model.CampaignLimits{Workers: 1, RPS: 1, MaxTests: 10000, DurationSec: 120, ReqTimeoutMs: 30000},
		Mutations: model.MutationConfig{Params: true, Param: []string{"remove"}, Intensity: 1},
		Anomaly:   model.AnomalyConfig{Detect5xx: true}, Triage: model.TriageConfig{ConfirmRuns: 1}}
	var creation operations.Operation
	restarted.request(t, http.MethodPost, "/api/v1/campaigns", map[string]any{"name": "desktop isolated acceptance", "recording_ids": []string{seedID}, "config": config}, uuid.NewString(), http.StatusAccepted, &creation)
	creation = restarted.operation(t, creation.ID)
	if creation.Status != "COMPLETED" || creation.ResourceID == "" {
		t.Fatal("desktop campaign creation did not complete")
	}
	var start operations.Operation
	restarted.request(t, http.MethodPost, "/api/v1/campaigns/"+creation.ResourceID+"/start", nil, uuid.NewString(), http.StatusAccepted, &start)
	start = restarted.operation(t, start.ID)
	if start.Status != "COMPLETED" || start.RunID == "" {
		t.Fatal("desktop campaign start did not complete")
	}
	select {
	case <-entered:
	case <-time.After(15 * time.Second):
		t.Fatal("desktop campaign did not reach its isolated target")
	}
	var campaign controlapi.CampaignView
	restarted.request(t, http.MethodGet, "/api/v1/campaigns/"+creation.ResourceID, nil, "", http.StatusOK, &campaign)
	if campaign.Status != model.CampaignRunning {
		t.Fatal("desktop activity fixture is not running")
	}
	restarted.activity(t, true)
	restarted.shutdown(t)
	f.requirePGStopped(t)
	restarted.assertPrivateLog(t)

	brokenOutput := f.start(t, false)
	brokenOutput.ready(t)
	brokenOutput.recording(t, seedID)
	brokenOutput.closeOutput(t)
	f.requirePGStopped(t)
	brokenOutput.assertPrivateLog(t)
}

type desktopAcceptanceFixture struct {
	contents string
	root     string
	profile  string
	env      []string
	children []*desktopAcceptanceProcess
}

type desktopAcceptanceProcess struct {
	cmd             *exec.Cmd
	input           io.WriteCloser
	inputMu         sync.Mutex
	output          *os.File
	log             *os.File
	events          chan desktopEvent
	scanErr         error // Read after events closes.
	done            chan struct{}
	exitErr         error // Read after done closes.
	expectedFailure bool
	token           string
	origin          string
	api             *productProcess
	transport       *http.Transport
}

func newDesktopAcceptanceFixture(t *testing.T, contents string) *desktopAcceptanceFixture {
	t.Helper()
	root, err := os.MkdirTemp("/private/tmp", "ffuuzz-desktop-acceptance-")
	if err != nil {
		t.Fatal("cannot create a private desktop acceptance directory")
	}
	f := &desktopAcceptanceFixture{contents: contents, root: root, profile: filepath.Join(root, "profile")}
	t.Cleanup(func() { f.cleanup(t) })
	for _, path := range []string{root, f.profile, filepath.Join(root, "home"), filepath.Join(root, "tmp")} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal("cannot prepare the private desktop fixture")
		}
	}
	f.env = desktopAcceptanceEnvironment(root)
	return f
}

func desktopAcceptanceEnvironment(root string) []string {
	var env []string
	for _, value := range os.Environ() {
		key, _, _ := strings.Cut(value, "=")
		if strings.HasPrefix(key, "FFUUZZ_") || strings.HasPrefix(key, "PG") || strings.HasPrefix(key, "DYLD_") || strings.HasPrefix(key, "LD_") {
			continue
		}
		switch key {
		case "PATH", "HOME", "TMPDIR", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy":
			continue
		}
		env = append(env, value)
	}
	return append(env, "PATH=/usr/bin:/bin", "HOME="+filepath.Join(root, "home"), "TMPDIR="+filepath.Join(root, "tmp"),
		"FFUUZZ_PROXY_ADDRESS=127.0.0.1:0", "FFUUZZ_LLM_ENABLED=false", "FFUUZZ_AUTOPILOT_ENABLED=false",
		"FFUUZZ_SHUTDOWN_TIMEOUT=5s", "FFUUZZ_DB_MAX_OPEN_CONNS=8", "FFUUZZ_DB_MAX_IDLE_CONNS=2")
}

func (f *desktopAcceptanceFixture) start(t *testing.T, expectedFailure bool) *desktopAcceptanceProcess {
	t.Helper()
	log, err := os.CreateTemp(f.root, "backend-*.log")
	if err != nil {
		t.Fatal("cannot open the private backend log")
	}
	output, childOutput, err := os.Pipe()
	if err != nil {
		_ = log.Close()
		t.Fatal("cannot create the desktop event pipe")
	}
	cmd := exec.Command(filepath.Join(f.contents, "MacOS", "ffuuzz-core"), "desktop", "-bundle-dir", f.contents, "-profile-dir", f.profile)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = f.root, f.env, childOutput, log
	input, err := cmd.StdinPipe()
	if err != nil {
		_ = output.Close()
		_ = childOutput.Close()
		_ = log.Close()
		t.Fatal("cannot create the desktop command pipe")
	}
	if err := cmd.Start(); err != nil {
		_ = input.Close()
		_ = output.Close()
		_ = childOutput.Close()
		_ = log.Close()
		t.Fatal("cannot start the packaged desktop backend")
	}
	_ = childOutput.Close()
	p := &desktopAcceptanceProcess{cmd: cmd, input: input, output: output, log: log,
		events: make(chan desktopEvent, 64), done: make(chan struct{}), expectedFailure: expectedFailure}
	f.children = append(f.children, p)
	go func() {
		p.exitErr = cmd.Wait()
		close(p.done)
	}()
	go func() {
		defer close(p.events)
		scanner := bufio.NewScanner(output)
		scanner.Buffer(make([]byte, 1024), 64<<10)
		for scanner.Scan() {
			var event desktopEvent
			decoder := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&event) != nil || decoder.Decode(new(any)) != io.EOF || event.Schema != 1 || event.Type != "ready" && event.Token != "" {
				p.scanErr = errors.New("invalid desktop event")
				return
			}
			p.events <- event
		}
		if scanner.Err() != nil {
			p.scanErr = errors.New("desktop event stream failed")
		}
	}()
	return p
}

func (p *desktopAcceptanceProcess) next(t *testing.T, timer <-chan time.Time) desktopEvent {
	t.Helper()
	select {
	case event, ok := <-p.events:
		if !ok {
			if p.scanErr != nil {
				t.Fatal("desktop protocol failed; private diagnostics retained", p.scanErr)
			}
			t.Fatal("desktop exited before its expected event")
		}
		return event
	case <-timer:
		t.Fatal("desktop event timed out; private diagnostics retained")
	}
	return desktopEvent{}
}

func (p *desktopAcceptanceProcess) ready(t *testing.T) {
	t.Helper()
	timer := time.NewTimer(4 * time.Minute)
	defer timer.Stop()
	for {
		event := p.next(t, timer.C)
		if event.Type == "stage" {
			continue
		}
		if event.Type != "ready" || !event.ManagedDatabase {
			t.Fatal("packaged desktop did not report managed readiness")
		}
		u, err := url.Parse(event.URL)
		if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Port() == "0" || u.User != nil || u.Path != "/ui/" || u.RawQuery != "" || u.Fragment != "" {
			t.Fatal("desktop readiness did not pin a private loopback origin")
		}
		token, err := hex.DecodeString(event.Token)
		if err != nil || len(token) != 32 || hex.EncodeToString(token) != event.Token {
			t.Fatal("desktop readiness token is invalid")
		}
		p.token, p.origin = event.Token, u.Scheme+"://"+u.Host
		p.transport = &http.Transport{Proxy: nil}
		// Allow the browser discovery's ten-second signature check to return its result.
		p.api = &productProcess{base: p.origin, client: &http.Client{Timeout: 30 * time.Second,
			Transport:     desktopAcceptanceBearer{base: p.transport, host: u.Host, token: p.token},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
		return
	}
}

type desktopAcceptanceBearer struct {
	base  http.RoundTripper
	host  string
	token string
}

func (b desktopAcceptanceBearer) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Scheme != "http" || request.URL.Host != b.host || request.URL.User != nil {
		return nil, errors.New("desktop acceptance refuses a foreign destination")
	}
	copy := request.Clone(request.Context())
	copy.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(copy)
}

func (p *desktopAcceptanceProcess) request(t *testing.T, method, path string, body any, key string, status int, out any) productResponse {
	t.Helper()
	response, err := p.api.request(context.Background(), method, path, body, key)
	if err != nil || response.status != status {
		t.Fatalf("desktop %s %s failed: status=%d request_error=%T deadline_exceeded=%t", method, path, response.status, err, errors.Is(err, context.DeadlineExceeded))
	}
	if bytes.Contains(response.body, []byte(p.token)) {
		t.Fatal("desktop response exposed its private API token")
	}
	if out != nil && json.Unmarshal(response.body, out) != nil {
		t.Fatal("desktop response is invalid")
	}
	return response
}

func (p *desktopAcceptanceProcess) checkAccessAndSPA(t *testing.T) {
	t.Helper()
	plain := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer plain.CloseIdleConnections()
	for _, tc := range []struct {
		host, origin string
		auth         bool
		status       int
	}{
		{status: http.StatusUnauthorized},
		{origin: p.origin, auth: true, status: http.StatusOK},
		{host: "localhost:" + strings.TrimPrefix(p.origin, "http://127.0.0.1:"), auth: true, status: http.StatusForbidden},
		{origin: "http://localhost:" + strings.TrimPrefix(p.origin, "http://127.0.0.1:"), auth: true, status: http.StatusForbidden},
	} {
		request, _ := http.NewRequest(http.MethodGet, p.origin+"/healthz", nil)
		request.Host = tc.host
		if tc.origin != "" {
			request.Header.Set("Origin", tc.origin)
		}
		if tc.auth {
			request.Header.Set("Authorization", "Bearer "+p.token)
		}
		response, err := plain.Do(request)
		if err != nil {
			t.Fatal("desktop access probe failed")
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		_ = response.Body.Close()
		if response.StatusCode != tc.status {
			t.Fatalf("desktop access policy: status=%d want=%d", response.StatusCode, tc.status)
		}
	}
	page := p.request(t, http.MethodGet, "/ui/", nil, "", http.StatusOK, nil)
	if !bytes.Contains(page.body, []byte(`id="root"`)) || !strings.Contains(page.header.Get("Content-Security-Policy"), "default-src 'self'") {
		t.Fatal("desktop SPA root or resource policy is missing")
	}
	assets := regexp.MustCompile(`(?:src|href)="(/ui/assets/[^"?#]+)"`).FindAllSubmatch(page.body, -1)
	if len(assets) == 0 {
		t.Fatal("desktop SPA has no packaged assets")
	}
	for _, asset := range assets {
		response := p.request(t, http.MethodGet, string(asset[1]), nil, "", http.StatusOK, nil)
		if len(response.body) == 0 || strings.Contains(response.header.Get("Content-Type"), "text/html") {
			t.Fatal("desktop asset route returned a SPA fallback")
		}
	}
}

func (p *desktopAcceptanceProcess) command(kind, id string) error {
	p.inputMu.Lock()
	defer p.inputMu.Unlock()
	return json.NewEncoder(p.input).Encode(struct {
		Schema int    `json:"schema"`
		Type   string `json:"type"`
		ID     string `json:"id,omitempty"`
	}{1, kind, id})
}

func (p *desktopAcceptanceProcess) activity(t *testing.T, active bool) {
	t.Helper()
	id := uuid.NewString()
	if p.command("activity", id) != nil {
		t.Fatal("desktop activity command failed")
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		event := p.next(t, timer.C)
		if event.Type == "stage" {
			continue
		}
		if event.Type != "activity" || event.ID != id || !event.Known || event.Active != active {
			t.Fatal("desktop activity did not reflect current work")
		}
		return
	}
}

func (p *desktopAcceptanceProcess) rejected(t *testing.T) {
	t.Helper()
	timer := time.NewTimer(4 * time.Minute)
	defer timer.Stop()
	sawError := false
	for {
		event := p.next(t, timer.C)
		switch event.Type {
		case "stage":
		case "error":
			sawError = true
		case "stopped":
			if !sawError || event.OK {
				t.Fatal("second desktop instance did not fail closed")
			}
			p.waitExit(t, false)
			return
		default:
			t.Fatal("second desktop instance acquired the active profile")
		}
	}
}

func (p *desktopAcceptanceProcess) shutdown(t *testing.T) {
	t.Helper()
	if p.command("shutdown", "") != nil {
		t.Fatal("desktop shutdown command failed")
	}
	timer := time.NewTimer(60 * time.Second)
	defer timer.Stop()
	for {
		event := p.next(t, timer.C)
		if event.Type == "stage" {
			continue
		}
		if event.Type != "stopped" || !event.OK {
			t.Fatal("desktop did not acknowledge a complete shutdown")
		}
		p.waitExit(t, true)
		return
	}
}

func (p *desktopAcceptanceProcess) waitExit(t *testing.T, success bool) {
	t.Helper()
	select {
	case <-p.done:
		if (p.exitErr == nil) != success {
			t.Fatal("desktop process returned an unexpected exit status")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("desktop reported stopped without exiting")
	}
}

func (p *desktopAcceptanceProcess) closeOutput(t *testing.T) {
	t.Helper()
	if p.output.Close() != nil {
		t.Fatal("cannot close the host event reader")
	}
	// Keep stdin open; the next event must reach a closed stdout pipe.
	if p.command("activity", uuid.NewString()) != nil {
		t.Fatal("desktop activity command failed before the broken-pipe probe")
	}
	select {
	case <-p.done:
		if p.exitErr != nil {
			t.Fatal("broken stdout terminated desktop without a clean runtime exit")
		}
	case <-time.After(60 * time.Second):
		t.Fatal("broken stdout did not cancel and drain the desktop runtime")
	}
}

func (p *desktopAcceptanceProcess) recording(t *testing.T, id string) {
	t.Helper()
	var page operations.RecordingEntryPage
	p.request(t, http.MethodGet, "/api/v1/recordings/"+id+"/entries?limit=1", nil, "", http.StatusOK, &page)
	if page.RecordingID != id || len(page.Items) != 1 || page.Items[0].Request.Path != "/desktop" {
		t.Fatal("desktop restart lost or changed the imported recording")
	}
}

func (p *desktopAcceptanceProcess) operation(t *testing.T, id string) operations.Operation {
	t.Helper()
	if _, err := uuid.Parse(id); err != nil {
		t.Fatal("desktop operation has no valid identity")
	}
	var operation operations.Operation
	productEventually(t, func() bool {
		p.request(t, http.MethodGet, "/api/v1/operations/"+id, nil, "", http.StatusOK, &operation)
		return operation.State().Terminal()
	})
	return operation
}

func (f *desktopAcceptanceFixture) caIdentity(t *testing.T) [2][32]byte {
	t.Helper()
	var result [2][32]byte
	for i, name := range []string{"ca.pem", "ca.key"} {
		path := filepath.Join(f.profile, "certs", name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > 64<<10 || name == "ca.key" && info.Mode().Perm() != 0o600 {
			t.Fatal("desktop profile CA is missing or unsafe")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("desktop profile CA is unreadable")
		}
		result[i] = sha256.Sum256(data)
	}
	return result
}

func (p *desktopAcceptanceProcess) assertPrivateLog(t *testing.T) {
	t.Helper()
	info, err := p.log.Stat()
	if err != nil || info.Mode().Perm() != 0o600 || info.Size() > 8<<20 {
		t.Fatal("desktop diagnostic log is not private and bounded")
	}
	data, err := os.ReadFile(p.log.Name())
	if err != nil || bytes.Contains(data, []byte(p.token)) {
		t.Fatal("desktop diagnostics exposed the private API token or are unreadable")
	}
}

func (f *desktopAcceptanceFixture) pgStopped() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(f.contents, "MacOS", "pg", "pg_ctl"), "status", "-D", filepath.Join(f.profile, "cluster", "pgdata"))
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = f.root, f.env, io.Discard, io.Discard
	err := cmd.Run()
	var exited *exec.ExitError
	return errors.As(err, &exited) && exited.ExitCode() == 3
}

func (f *desktopAcceptanceFixture) requirePGStopped(t *testing.T) {
	t.Helper()
	if !f.pgStopped() {
		t.Fatal("desktop exited without a confirmed stopped PostgreSQL cluster")
	}
}

func (f *desktopAcceptanceFixture) cleanup(t *testing.T) {
	t.Helper()
	allExited := true
	needsRecovery := false
	for i := len(f.children) - 1; i >= 0; i-- {
		p := f.children[i]
		select {
		case <-p.done:
		default:
			_ = p.command("shutdown", "")
			_ = p.input.Close()
			select {
			case <-p.done:
			case <-time.After(60 * time.Second):
				_ = p.cmd.Process.Kill()
				needsRecovery = true
				t.Error("desktop backend required forced fixture cleanup")
				select {
				case <-p.done:
				case <-time.After(5 * time.Second):
					allExited = false
				}
			}
		}
		select {
		case <-p.done:
			if p.exitErr != nil && !p.expectedFailure {
				needsRecovery = true
				t.Error("desktop backend exited unsuccessfully; private diagnostics retained")
			}
		default:
		}
		if p.transport != nil {
			p.transport.CloseIdleConnections()
		}
		_ = p.input.Close()
		_ = p.output.Close()
		_ = p.log.Close()
	}
	if allExited && len(f.children) == 0 {
		_ = os.RemoveAll(f.root)
		return
	}
	stopped := allExited && !needsRecovery && f.pgStopped()
	if allExited && !stopped {
		// Reuse the manager's identity checks; never signal a PID from a file.
		manager, err := localdb.New(localdb.Config{BundleDir: f.contents, ProfileDir: f.profile})
		if err == nil {
			start, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			_, startErr := manager.Start(start)
			cancel()
			stop, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			stopErr := manager.Close(stop)
			cancel()
			stopped = startErr == nil && stopErr == nil && f.pgStopped()
		}
	}
	// Unknown bootstrap/orphan state is retained rather than deleting live data.
	if stopped {
		if t.Failed() {
			t.Logf("stopped desktop fixture and private diagnostics retained: %s", f.root)
			return
		}
		dataDir := filepath.Join(f.profile, "cluster", "pgdata")
		err := filepath.WalkDir(f.profile, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.Name() == "postmaster.pid" && filepath.Dir(path) != dataDir {
				return errors.New("unverified bootstrap cluster")
			}
			return nil
		})
		if err == nil {
			if err := os.RemoveAll(f.root); err != nil {
				t.Error("cannot remove the stopped desktop fixture")
			}
			return
		}
	}
	t.Errorf("desktop fixture retained because PostgreSQL shutdown is unconfirmed: %s", f.root)
}

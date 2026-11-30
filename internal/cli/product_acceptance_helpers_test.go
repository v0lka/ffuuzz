package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/controlapi"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
)

// Acceptance may manage processes and terminate sessions only in this database.
func validateProductTestDSN(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/ffuuzz_product_acceptance" || u.Fragment != "" {
		return errors.New("a dedicated 127.0.0.1 PostgreSQL database named ffuuzz_product_acceptance is required")
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return errors.New("invalid acceptance database options")
	}
	for key, values := range q {
		if (key != "sslmode" && key != "connect_timeout") || len(values) != 1 {
			return errors.New("only sslmode and connect_timeout options are allowed")
		}
	}
	return nil
}

type productResponse struct {
	status int
	header http.Header
	body   []byte
}

type productProcess struct {
	cmd    *exec.Cmd
	done   chan struct{}
	err    error // Written before done closes; readers wait on that channel.
	base   string
	proxy  string
	client *http.Client
}

// Filter project settings so an acceptance run cannot inherit real integrations.
func productEnvironment() []string {
	var env []string
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "FFUUZZ_") {
			env = append(env, value)
		}
	}
	return append(env, "FFUUZZ_SHUTDOWN_TIMEOUT=5s", "FFUUZZ_DB_MAX_OPEN_CONNS=8", "FFUUZZ_DB_MAX_IDLE_CONNS=2")
}

func productAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}

// Start the finished executable from a private directory without a project .env.
func startProduct(t *testing.T, binary, dsn, dir string, extraEnv ...string) *productProcess {
	t.Helper()
	return startProductWithLifetime(t, binary, dsn, dir, 3*time.Minute, extraEnv...)
}

// A real local model may need more time than deterministic product fixtures.
// Callers still provide a finite lifetime; cleanup always stops their process.
func startProductWithLifetime(t *testing.T, binary, dsn, dir string, lifetime time.Duration, extraEnv ...string) *productProcess {
	t.Helper()
	apiAddress, proxyAddress := productAddress(t), productAddress(t)
	ctx, cancel := context.WithTimeout(context.Background(), lifetime)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, binary, "serve", "-a", apiAddress, "-p", proxyAddress, "-d", dsn,
		"-o", filepath.Join(dir, "artifacts"), "-cert-memory-only", "-llm-enabled=false")
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, productEnvironment(), 3*time.Second
	cmd.Env = append(cmd.Env, "FFUUZZ_LOCAL_MODEL_DIR="+filepath.Join(dir, "local-model"))
	// Individual acceptance scenarios may enable isolated local integrations.
	cmd.Env = append(cmd.Env, extraEnv...)
	log, err := os.CreateTemp(dir, "product-*.log")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	cmd.Stdout, cmd.Stderr = log, log
	transport := &http.Transport{Proxy: nil}
	p := &productProcess{cmd: cmd, done: make(chan struct{}), base: "http://" + apiAddress, proxy: "http://" + proxyAddress,
		client: &http.Client{Timeout: 5 * time.Second, Transport: transport}}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { p.err = cmd.Wait(); close(p.done) }()
	t.Cleanup(func() {
		p.stop(t)
		transport.CloseIdleConnections()
		if t.Failed() {
			data, _ := os.ReadFile(log.Name())
			if len(data) > 8192 {
				data = data[len(data)-8192:]
			}
			t.Logf("product diagnostic tail:\n%s", data)
		}
	})
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-p.done:
			t.Fatalf("product exited during startup: %v", p.err)
		default:
		}
		response, err := p.request(context.Background(), http.MethodGet, "/healthz", nil, "")
		if err == nil && response.status == http.StatusOK {
			return p
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("product did not become healthy")
	return nil
}

// Always reap owned children; graceful shutdown has a bounded forced fallback.
func (p *productProcess) stop(t *testing.T) {
	t.Helper()
	select {
	case <-p.done:
		return
	default:
	}
	_ = p.cmd.Process.Signal(os.Interrupt)
	select {
	case <-p.done:
		if p.err != nil {
			t.Errorf("product graceful shutdown failed: %v", p.err)
		}
	case <-time.After(8 * time.Second):
		_ = p.cmd.Process.Kill()
		select {
		case <-p.done:
		case <-time.After(3 * time.Second):
		}
		t.Error("product exceeded its shutdown deadline")
	}
}

func (p *productProcess) request(ctx context.Context, method, path string, body any, key string) (productResponse, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return productResponse{}, err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.base+path, reader)
	if err != nil {
		return productResponse{}, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	r, err := p.client.Do(req)
	if err != nil {
		return productResponse{}, err
	}
	defer func() { _ = r.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(r.Body, (8<<20)+1))
	if len(data) > 8<<20 {
		return productResponse{}, errors.New("product response exceeded the acceptance budget")
	}
	response := productResponse{r.StatusCode, r.Header, data}
	if err != nil {
		return response, err
	}
	return response, checkProductWireResponse(method, path, response)
}

func (p *productProcess) mustRequest(t *testing.T, method, path string, body any, status int, out any) productResponse {
	t.Helper()
	r, err := p.request(context.Background(), method, path, body, "")
	if err != nil || r.status != status {
		t.Fatalf("%s %s: status=%d, error=%v, body=%s", method, path, r.status, err, r.body)
	}
	if out != nil {
		if err := json.Unmarshal(r.body, out); err != nil {
			t.Fatal("invalid product response", err)
		}
	}
	return r
}

func (p *productProcess) command(ctx context.Context, campaign, action, key string, run ...string) (operations.Operation, error) {
	if action == "stop" {
		id := ""
		if len(run) > 0 {
			id = run[0]
		} else {
			response, err := p.request(ctx, http.MethodGet, "/api/v1/campaigns/"+campaign, nil, "")
			if err != nil {
				return operations.Operation{}, err
			}
			var c controlapi.CampaignView
			if err := json.Unmarshal(response.body, &c); err != nil {
				return operations.Operation{}, err
			}
			id = c.ActiveRunID
		}
		action += "?run_id=" + id
	}
	r, err := p.request(ctx, http.MethodPost, "/api/v1/campaigns/"+campaign+"/"+action, nil, key)
	if err != nil {
		return operations.Operation{}, err
	}
	var o operations.Operation
	if r.status != http.StatusAccepted || json.Unmarshal(r.body, &o) != nil || o.ID == "" || o.Kind != strings.Split(action, "?")[0]+"_campaign" {
		return o, fmt.Errorf("campaign command rejected: status=%d, body=%s", r.status, r.body)
	}
	if r.header.Get("Location") != "/api/v1/operations/"+o.ID || r.header.Get("Cache-Control") != "no-store" {
		return o, errors.New("command receipt location or cache policy is invalid")
	}
	return o, nil
}

func productEventually(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("product acceptance condition did not become true")
}

// A fresh runtime and subsequent mutations expose the primary database count.
func productCorpusMatchesStorage(t *testing.T, p *productProcess, database *sql.DB) {
	t.Helper()
	productEventually(t, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var expected int64
		if err := database.QueryRowContext(ctx, "SELECT count(*) FROM recordings").Scan(&expected); err != nil {
			t.Fatal(err)
		}
		r := p.mustRequest(t, http.MethodGet, "/metrics", nil, http.StatusOK, nil)
		for _, line := range strings.Split(string(r.body), "\n") {
			if strings.HasPrefix(line, "ffuuzz_corpus_size ") {
				var got float64
				if _, err := fmt.Sscanf(line, "ffuuzz_corpus_size %f", &got); err != nil {
					t.Fatal("invalid corpus gauge", err)
				}
				return got == float64(expected)
			}
		}
		t.Fatal("product has no storage-backed corpus metric")
		return false
	})
}

// Two retained connections distinguish native sessions from single-session adapters.
func productDatabase(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	database, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal("open acceptance database", err)
	}
	database.SetMaxOpenConns(4)
	t.Cleanup(func() { _ = database.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first, err := database.Conn(ctx)
	if err != nil {
		t.Fatal("connect to acceptance PostgreSQL", err)
	}
	defer func() { _ = first.Close() }()
	second, err := database.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	var a, b int
	if err := first.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&a); err != nil {
		t.Fatal(err)
	}
	if err := second.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&b); err != nil || a == b {
		t.Fatal("independent PostgreSQL sessions required", err)
	}
	return database
}

// Creation acceptance is observed separately from the resulting campaign view.
func (p *productProcess) mustCreateCampaign(t *testing.T, body any) controlapi.CampaignView {
	t.Helper()
	response, err := p.request(context.Background(), http.MethodPost, "/api/v1/campaigns", body, uuid.NewString())
	var accepted operations.Operation
	if err != nil || response.status != http.StatusAccepted || json.Unmarshal(response.body, &accepted) != nil || accepted.Kind != "create_campaign" || response.header.Get("Location") != "/api/v1/operations/"+accepted.ID {
		t.Fatalf("campaign acceptance failed: status=%d error=%v body=%s", response.status, err, response.body)
	}
	done := productOperation(t, p, accepted.ID)
	if done.Status != "COMPLETED" || done.ResourceID == "" || done.ResourceID != accepted.ResourceID {
		t.Fatalf("campaign creation failed: %+v", done)
	}
	var campaign controlapi.CampaignView
	p.mustRequest(t, http.MethodGet, "/api/v1/campaigns/"+done.ResourceID, nil, http.StatusOK, &campaign)
	return campaign
}

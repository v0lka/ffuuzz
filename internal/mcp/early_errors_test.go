package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"ffuuzz/internal/operations"
)

const earlyErrorCanary = "PRIVATE_EARLY_CLIENT_INPUT_"

type earlyErrorRequest struct {
	name, method, params, id string
	code                     int
}

type earlyErrorResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	} `json:"error"`
}

// These fail before receiving middleware can redact the SDK's diagnostics.
func earlyErrorRequests(t *testing.T, version string) []earlyErrorRequest {
	t.Helper()
	private := strings.Repeat(earlyErrorCanary, (300<<10)/len(earlyErrorCanary)+1)
	params, err := json.Marshal(map[string]any{"name": 7, "arguments": map[string]string{"value": private}, "_meta": earlyErrorMeta(version)})
	if err != nil {
		t.Fatal(err)
	}
	scalar, err := json.Marshal(private)
	if err != nil {
		t.Fatal(err)
	}
	listParams, err := json.Marshal(map[string]any{"cursor": 7, "extra": private, "_meta": earlyErrorMeta(version)})
	if err != nil {
		t.Fatal(err)
	}
	return []earlyErrorRequest{
		{name: "typed_params", method: "tools/call", params: string(params), id: "9007199254740993", code: -32602},
		{name: "typed_list_params", method: "tools/list", params: string(listParams), id: `"9007199254740993"`, code: -32602},
		{name: "scalar_params", method: "tools/list", params: string(scalar), id: `"scalar-request"`, code: -32602},
		{name: "unknown_method", method: private, params: `{}`, id: `"unknown-request"`, code: -32601},
	}
}

func earlyErrorMeta(version string) map[string]any {
	if version < "2026-07-28" {
		return nil
	}
	return map[string]any{sdk.MetaKeyProtocolVersion: version, sdk.MetaKeyClientCapabilities: map[string]any{}}
}

func (r earlyErrorRequest) wire(t *testing.T) string {
	t.Helper()
	method, err := json.Marshal(r.method)
	if err != nil {
		t.Fatal(err)
	}
	return `{"jsonrpc":"2.0","id":` + r.id + `,"method":` + string(method) + `,"params":` + r.params + `}`
}

func assertEarlyErrorBound(t *testing.T, body []byte) {
	t.Helper()
	if len(body) > operations.MaxOutputBytes || bytes.Contains(body, []byte(earlyErrorCanary)) {
		t.Fatalf("SDK diagnostic reflected client input or exceeded output limit: %d bytes", len(body))
	}
}

// Retain raw IDs: decoding through float64 would hide a correlation regression.
func assertEarlyError(t *testing.T, body []byte, id string, code int) {
	t.Helper()
	assertEarlyErrorBound(t, body)
	var reply earlyErrorResponse
	if err := json.Unmarshal(body, &reply); err != nil {
		t.Fatal("invalid protocol response", err)
	}
	if reply.JSONRPC != "2.0" || string(reply.ID) != id || reply.Error == nil || reply.Error.Code != code || len(reply.Error.Data) != 0 || len(reply.Result) != 0 {
		t.Fatalf("protocol error changed correlation or error contract: %s", body)
	}
}

// The legacy HTTP transport sends SSE; newer protocol errors are plain JSON.
func earlyHTTPMessages(t *testing.T, body []byte) []json.RawMessage {
	t.Helper()
	var messages []json.RawMessage
	appendMessage := func(data []byte) {
		if bytes.HasPrefix(bytes.TrimSpace(data), []byte("[")) {
			var batch []json.RawMessage
			if err := json.Unmarshal(data, &batch); err != nil {
				t.Fatal(err)
			}
			messages = append(messages, batch...)
		} else {
			messages = append(messages, bytes.Clone(data))
		}
	}
	if json.Valid(body) {
		appendMessage(body)
	} else {
		for _, line := range bytes.Split(body, []byte("\n")) {
			if data, ok := bytes.CutPrefix(line, []byte("data: ")); ok {
				appendMessage(data)
			}
		}
	}
	if len(messages) == 0 {
		t.Fatal("missing JSON-RPC response")
	}
	return messages
}

func observeEarlyDispatch(s *Server) *atomic.Int32 {
	var entered atomic.Int32
	s.SDK.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			if method == "tools/call" || method == "tools/list" {
				entered.Add(1)
			}
			return next(ctx, method, req)
		}
	})
	return &entered
}

func testEarlyHTTPErrorContract(t *testing.T, compat bool) {
	t.Helper()
	for _, version := range []string{"2025-11-25", "2026-07-28"} {
		t.Run(version, func(t *testing.T) {
			s, _, _, _ := fixture(t)
			entered := observeEarlyDispatch(s)
			token := strings.Repeat("early-error-token-", 3)
			handler := s.HTTP(token, nil)
			for _, test := range earlyErrorRequests(t, version) {
				t.Run(test.name, func(t *testing.T) {
					req := controlHTTPRequest(token, test.wire(t))
					req.Header.Set("MCP-Protocol-Version", version)
					req.Header.Set("Mcp-Method", test.method)
					if test.method == "tools/call" {
						req.Header.Set("Mcp-Name", "create_campaign")
					}
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, req)
					body := response.Body.Bytes()
					assertEarlyErrorBound(t, body)
					// The SDK rejects unknown methods before creating a legacy HTTP stream.
					if version == "2025-11-25" && test.name == "unknown_method" {
						if response.Code != http.StatusBadRequest || strings.TrimSpace(string(body)) != "JSON RPC not handled: unsupported method" {
							t.Fatalf("legacy transport rejection changed: status=%d body=%s", response.Code, body)
						}
						return
					}
					code, status := test.code, http.StatusOK
					if compat && (test.name == "typed_list_params" || version < "2026-07-28" && test.name != "unknown_method") {
						code = 0
					}
					// Current HTTP validates its name header before typed parameter decoding.
					if version >= "2026-07-28" && test.name == "typed_params" {
						code = sdk.CodeHeaderMismatch
					}
					if version >= "2026-07-28" && code != 0 {
						status = http.StatusBadRequest
						if test.name == "unknown_method" {
							status = http.StatusNotFound
						}
					}
					if response.Code != status {
						t.Fatalf("HTTP status=%d, want %d", response.Code, status)
					}
					messages := earlyHTTPMessages(t, body)
					if len(messages) != 1 {
						t.Fatalf("unexpected response count: %d", len(messages))
					}
					assertEarlyError(t, messages[0], test.id, code)
				})
			}
			if entered.Load() != 0 {
				t.Fatal("malformed outer params reached receiving middleware", entered.Load())
			}
		})
	}
}

func TestEarlySDKHTTPErrorsArePrivateAndPreserveProtocol(t *testing.T) {
	testEarlyHTTPErrorContract(t, false)
}

// Exercise the same newline-framed transport and frame limit as the stdio CLI.
func testEarlyIOErrorContract(t *testing.T, compat bool) {
	t.Helper()
	s, campaigns, findings, crawls := fixture(t)
	entered := observeEarlyDispatch(s)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	inputR, inputW := io.Pipe()
	outputR, outputW := io.Pipe()
	closePipes := func() {
		_ = inputR.Close()
		_ = inputW.Close()
		_ = outputR.Close()
		_ = outputW.Close()
	}
	stopClose := context.AfterFunc(ctx, closePipes)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = s.SDK.Run(ctx, &sdk.IOTransport{Reader: inputR, Writer: outputW, MaxLineLength: operations.MaxImportBytes + (1 << 20)})
	}()
	t.Cleanup(func() {
		cancel()
		stopClose()
		closePipes()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("stdio server did not drain")
		}
	})
	reader := bufio.NewReader(outputR)
	send := func(raw string) {
		t.Helper()
		if _, err := fmt.Fprintln(inputW, raw); err != nil {
			t.Fatal("stdio write failed", err)
		}
	}
	exchange := func(raw string) []byte {
		t.Helper()
		send(raw)
		body, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatal("stdio frame missing", err)
		}
		return body
	}
	initialized := exchange(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"early-error-test","version":"1"}}}`)
	if !bytes.Contains(initialized, []byte(`"protocolVersion":"2025-11-25"`)) {
		t.Fatal("stdio initialization failed")
	}
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	for _, test := range earlyErrorRequests(t, "2025-11-25") {
		t.Run(test.name, func(t *testing.T) {
			code := test.code
			if compat {
				code = 0
			}
			assertEarlyError(t, exchange(test.wire(t)), test.id, code)
		})
	}
	// Notifications must not gain responses, and later valid calls must still work.
	cases := earlyErrorRequests(t, "2025-11-25")
	unknown := cases[len(cases)-1]
	method, _ := json.Marshal(unknown.method)
	send(`{"jsonrpc":"2.0","method":` + string(method) + `,"params":{}}`)
	send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":` + cases[2].params + `}`)
	var ping earlyErrorResponse
	if err := json.Unmarshal(exchange(`{"jsonrpc":"2.0","id":"after-notifications","method":"ping","params":{}}`), &ping); err != nil || string(ping.ID) != `"after-notifications"` || ping.Error != nil || len(ping.Result) == 0 {
		t.Fatal("notifications replied or damaged the stdio session", err)
	}
	if entered.Load() != 0 {
		t.Fatal("malformed outer params reached receiving middleware", entered.Load())
	}
	campaigns.mu.Lock()
	defer campaigns.mu.Unlock()
	findings.mu.Lock()
	defer findings.mu.Unlock()
	crawls.mu.Lock()
	defer crawls.mu.Unlock()
	if campaigns.creates != 0 || campaigns.starts != 0 || campaigns.stops != 0 || findings.enqueues != 0 || crawls.starts != 0 {
		t.Fatal("invalid frames caused application side effects")
	}
}

func TestEarlySDKStdioErrorsArePrivateAndPreserveProtocol(t *testing.T) {
	testEarlyIOErrorContract(t, false)
}

// Keep supported legacy batches and notification acknowledgments unchanged.
func TestEarlySDKHTTPBatchAndNotificationSemantics(t *testing.T) {
	for _, version := range []string{"2025-03-26", "2025-11-25", "2026-07-28"} {
		t.Run(version, func(t *testing.T) {
			s, _, _, _ := fixture(t)
			entered := observeEarlyDispatch(s)
			token := strings.Repeat("early-error-token-", 3)
			handler := s.HTTP(token, nil)
			post := func(body, method string) *httptest.ResponseRecorder {
				req := controlHTTPRequest(token, body)
				req.Header.Set("MCP-Protocol-Version", version)
				req.Header.Set("Mcp-Method", method)
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, req)
				assertEarlyErrorBound(t, response.Body.Bytes())
				return response
			}
			notification := post(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"unknown-request"}}`, "notifications/cancelled")
			if notification.Code != http.StatusAccepted || notification.Body.Len() != 0 {
				t.Fatal("notification gained a JSON-RPC response", notification.Code)
			}
			invalid := earlyErrorRequests(t, version)[1]
			params, err := json.Marshal(map[string]any{"_meta": earlyErrorMeta(version)})
			if err != nil {
				t.Fatal(err)
			}
			batch := post("["+invalid.wire(t)+`,{"jsonrpc":"2.0","id":"valid-batch","method":"tools/list","params":`+string(params)+"}]", "tools/list")
			if version >= "2025-06-18" {
				if batch.Code != http.StatusBadRequest || entered.Load() != 0 {
					t.Fatal("unsupported batch was dispatched", batch.Code, entered.Load())
				}
				return
			}
			if batch.Code != http.StatusOK {
				t.Fatal("supported legacy batch was rejected", batch.Code)
			}
			messages := earlyHTTPMessages(t, batch.Body.Bytes())
			if len(messages) != 2 || entered.Load() != 1 {
				t.Fatal("legacy batch dispatch changed", len(messages), entered.Load())
			}
			seen := map[string]bool{}
			for _, message := range messages {
				var reply earlyErrorResponse
				if err := json.Unmarshal(message, &reply); err != nil {
					t.Fatal(err)
				}
				id := string(reply.ID)
				if seen[id] {
					t.Fatal("duplicate legacy batch response", id)
				}
				seen[id] = true
				switch id {
				case invalid.id:
					assertEarlyError(t, message, invalid.id, invalid.code)
				case `"valid-batch"`:
					if reply.Error != nil || len(reply.Result) == 0 {
						t.Fatal("valid batch member failed")
					}
				default:
					t.Fatal("unexpected batch response ID", id)
				}
			}
		})
	}
}

// Compatibility flags are read during SDK initialization, so isolate the process.
func TestEarlySDKErrorsCompatibility(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestEarlySDKCompatibilityHelper$", "-test.timeout=15s")
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "MCPGODEBUG=") && !strings.HasPrefix(value, "FFUUZZ_EARLY_SDK_HELPER=") {
			cmd.Env = append(cmd.Env, value)
		}
	}
	cmd.Env = append(cmd.Env, "FFUUZZ_EARLY_SDK_HELPER=1", "MCPGODEBUG=nowrapinvalidparams=1,nomethodnotfoundcodeinerror=1")
	output, err := cmd.CombinedOutput()
	if err != nil || bytes.Contains(output, []byte(earlyErrorCanary)) {
		t.Fatalf("SDK compatibility regression: %v\n%s", err, output)
	}
}

func TestEarlySDKCompatibilityHelper(t *testing.T) {
	if os.Getenv("FFUUZZ_EARLY_SDK_HELPER") != "1" {
		t.Skip("SDK compatibility subprocess helper")
	}
	t.Run("HTTP", func(t *testing.T) { testEarlyHTTPErrorContract(t, true) })
	t.Run("stdio", func(t *testing.T) { testEarlyIOErrorContract(t, true) })
}

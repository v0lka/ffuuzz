package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"ffuuzz/internal/operations"
)

const versionErrorCanary = "PRIVATE_VERSION_DIAGNOSTIC_"

func versionErrorInput() string {
	return strings.Repeat(versionErrorCanary, (300<<10)/len(versionErrorCanary)+1)
}

// Rebinding rejection must not return the caller-controlled Host header.
func TestSDKHTTPHostDiagnosticIsPrivate(t *testing.T) {
	s, _, _, _ := fixture(t)
	entered := observeEarlyDispatch(s)
	token := strings.Repeat("host-error-token-", 3)
	req := controlHTTPRequest(token, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	req.Host = versionErrorInput() + ":8080"
	req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080}))
	out := httptest.NewRecorder()
	s.HTTP(token, nil).ServeHTTP(out, req)
	assertVersionDiagnostic(t, out.Body.Bytes())
	if out.Code != http.StatusForbidden || entered.Load() != 0 {
		t.Fatal("untrusted Host was dispatched or changed status", out.Code)
	}
}

func assertVersionDiagnostic(t *testing.T, data []byte) {
	t.Helper()
	if len(data) > operations.MaxOutputBytes || bytes.Contains(data, []byte(versionErrorCanary)) {
		t.Fatalf("version diagnostic reflected input or exceeded its limit: %d bytes", len(data))
	}
}

// Unsupported-version errors retain the server's safe negotiation advertisement.
func assertVersionError(t *testing.T, data []byte, code int, supported []string) {
	t.Helper()
	assertVersionDiagnostic(t, data)
	var reply earlyErrorResponse
	if json.Unmarshal(data, &reply) != nil || string(reply.ID) != "9007199254740993" || reply.Error == nil || reply.Error.Code != code || len(reply.Result) != 0 {
		actualCode := 0
		if reply.Error != nil {
			actualCode = reply.Error.Code
		}
		t.Fatalf("version error changed its contract: bytes=%d id_bytes=%d error=%t code=%d want=%d result_bytes=%d", len(data), len(reply.ID), reply.Error != nil, actualCode, code, len(reply.Result))
	}
	if supported == nil {
		if len(reply.Error.Data) != 0 {
			t.Fatal("header mismatch gained error data")
		}
		return
	}
	var versions sdk.UnsupportedProtocolVersionData
	if json.Unmarshal(reply.Error.Data, &versions) != nil || !reflect.DeepEqual(versions.Supported, supported) || len(versions.Requested) > 64 {
		t.Fatal("unsupported-version error lost its bounded negotiation data")
	}
}

// Check the real FFUUZZ HTTP wrapper before application middleware or dispatch.
func TestSDKVersionAndHeaderDiagnosticsArePrivate(t *testing.T) {
	private := versionErrorInput()
	for _, protocol := range []string{"2025-11-25", "2026-07-28"} {
		t.Run(protocol, func(t *testing.T) {
			s, _, _, _ := fixture(t)
			entered := observeEarlyDispatch(s)
			token := strings.Repeat("version-error-token-", 3)
			handler := s.HTTP(token, nil)
			for _, name := range []string{"jsonrpc", "method_header", "name_header", "name_body", "meta_version", "header_version", "unsupported_version", "unsupported_batch", "initialize_params"} {
				t.Run(name, func(t *testing.T) {
					if name == "initialize_params" && protocol >= "2026-07-28" {
						t.Skip("initialize belongs to the legacy protocol")
					}
					method, headerMethod, jsonrpc := "tools/list", "tools/list", "2.0"
					headerVersion, headerName := protocol, ""
					meta := earlyErrorMeta(protocol)
					params := map[string]any{"_meta": meta}
					code, plain := sdk.CodeHeaderMismatch, false
					var supported []string
					switch name {
					case "jsonrpc":
						jsonrpc, plain = private, true
					case "method_header":
						headerMethod = private
					case "name_header", "name_body":
						method, headerMethod, headerName = "tools/call", "tools/call", "get_endpoint_tree"
						params["name"], params["arguments"] = "get_endpoint_tree", map[string]any{}
						if name == "name_header" {
							headerName = private
						} else {
							params["name"] = private
						}
					case "meta_version":
						params["_meta"] = map[string]any{sdk.MetaKeyProtocolVersion: private, sdk.MetaKeyClientCapabilities: map[string]any{}}
					case "header_version":
						headerVersion = private
						if protocol < "2026-07-28" {
							code = -32602
						}
					case "unsupported_version":
						headerVersion = private
						params["_meta"] = map[string]any{sdk.MetaKeyProtocolVersion: private, sdk.MetaKeyClientCapabilities: map[string]any{}}
						code, supported = sdk.CodeUnsupportedProtocolVersion, sdk.SupportedProtocolVersions()
					case "unsupported_batch":
						headerVersion, plain = private, true
					case "initialize_params":
						method, headerMethod, code = "initialize", "initialize", 0
						params = map[string]any{"protocolVersion": 7, "extra": private}
					}
					body, err := json.Marshal(map[string]any{"jsonrpc": jsonrpc, "id": json.Number("9007199254740993"), "method": method, "params": params})
					if err != nil {
						t.Fatal(err)
					}
					if name == "unsupported_batch" {
						body = append(append([]byte{'['}, body...), ']')
					}
					req := controlHTTPRequest(token, string(body))
					req.Header.Set("Mcp-Protocol-Version", headerVersion)
					req.Header.Set("Mcp-Method", headerMethod)
					if headerName != "" {
						req.Header.Set("Mcp-Name", headerName)
					}
					before := entered.Load()
					out := httptest.NewRecorder()
					handler.ServeHTTP(out, req)
					assertVersionDiagnostic(t, out.Body.Bytes())
					if plain {
						if out.Code != http.StatusBadRequest || entered.Load() != before {
							t.Fatal("invalid envelope was dispatched or changed its HTTP status", out.Code)
						}
						return
					}
					messages := earlyHTTPMessages(t, out.Body.Bytes())
					if len(messages) != 1 {
						t.Fatal("version request did not receive one reply")
					}
					// Legacy headers are advisory; do not start enforcing newer rules there.
					legacyName := protocol < "2026-07-28" && (name == "method_header" || name == "name_header" || name == "name_body")
					if legacyName {
						if out.Code != http.StatusOK || entered.Load() != before+1 {
							t.Fatal("legacy header handling changed", out.Code)
						}
						return
					}
					status := http.StatusBadRequest
					if name == "initialize_params" {
						status = http.StatusOK
					}
					if out.Code != status || entered.Load() != before {
						t.Fatal("early version rejection reached application dispatch or changed status", out.Code)
					}
					assertVersionError(t, messages[0], code, supported)
				})
			}
		})
	}
}

// The peer can retry a supported version after a bounded rejection, preserving IDs.
func TestSDKIOUnsupportedVersionRetainsNegotiation(t *testing.T) {
	s, _, _, _ := fixture(t)
	peer := newNumericIDPeer(t, s.SDK)
	meta := map[string]any{sdk.MetaKeyProtocolVersion: versionErrorInput(), sdk.MetaKeyClientCapabilities: map[string]any{}}
	params, err := json.Marshal(map[string]any{"_meta": meta})
	if err != nil {
		t.Fatal(err)
	}
	peer.send(t, earlyErrorRequest{method: "tools/list", id: "9007199254740993", params: string(params)}.wire(t))
	assertVersionError(t, peer.read(t), sdk.CodeUnsupportedProtocolVersion, sdk.SupportedProtocolVersions())
	for _, protocol := range []string{"2025-11-25", "2026-07-28"} {
		params, err := json.Marshal(map[string]any{"_meta": earlyErrorMeta(protocol)})
		if err != nil {
			t.Fatal(err)
		}
		peer.send(t, earlyErrorRequest{method: "tools/list", id: "9007199254740993", params: string(params)}.wire(t))
		body := peer.read(t)
		assertVersionDiagnostic(t, body)
		var reply earlyErrorResponse
		if json.Unmarshal(body, &reply) != nil || string(reply.ID) != "9007199254740993" || reply.Error != nil || len(reply.Result) == 0 {
			t.Fatal("supported-version retry lost negotiation or correlation")
		}
	}
}

// SDK clients must still negotiate when the server narrows its supported versions.
func TestSDKVersionNegotiationPreservesSupportedFallback(t *testing.T) {
	for _, version := range []string{"2025-11-25", "2026-07-28"} {
		t.Run(version, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			server := sdk.NewServer(&sdk.Implementation{Name: "version-negotiation", Version: "1"}, &sdk.ServerOptions{SupportedProtocolVersions: []string{version}})
			a, b := sdk.NewInMemoryTransports()
			session, err := server.Connect(ctx, a, nil)
			if err != nil {
				t.Fatal("server connection failed", err)
			}
			defer func() { _ = session.Close() }()
			client, err := sdk.NewClient(&sdk.Implementation{Name: "version-negotiation-client", Version: "1"}, nil).Connect(ctx, b, nil)
			if err != nil {
				t.Fatal("supported-version negotiation failed", err)
			}
			defer func() { _ = client.Close() }()
			if client.InitializeResult().ProtocolVersion != version {
				t.Fatal("negotiation selected an unsupported version")
			}
			if _, err := client.ListTools(ctx, nil); err != nil {
				t.Fatal("negotiated session cannot serve reads", err)
			}
		})
	}
}

// Initialization has a separate legacy decoder and retains its historical error code.
func TestSDKIOInitializeDiagnosticIsPrivate(t *testing.T) {
	s, _, _, _ := fixture(t)
	peer := newNumericIDPeer(t, s.SDK)
	params, err := json.Marshal(map[string]any{"protocolVersion": 7, "extra": versionErrorInput()})
	if err != nil {
		t.Fatal(err)
	}
	peer.send(t, earlyErrorRequest{method: "initialize", id: "9007199254740993", params: string(params)}.wire(t))
	assertVersionError(t, peer.read(t), 0, nil)
}

// Stateful rejection still advertises usable legacy versions without echoing the request.
func testSDKStatefulVersionDiagnostic(t *testing.T, plaintext bool) {
	t.Helper()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	server := sdk.NewServer(&sdk.Implementation{Name: "stateful-diagnostic", Version: "1"}, &sdk.ServerOptions{Logger: logger, GetSessionID: func() string { return "" }})
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, &sdk.StreamableHTTPOptions{Logger: logger})
	meta := map[string]any{sdk.MetaKeyProtocolVersion: versionErrorInput(), sdk.MetaKeyClientCapabilities: map[string]any{}}
	params, err := json.Marshal(map[string]any{"_meta": meta})
	if err != nil {
		t.Fatal(err)
	}
	req := controlHTTPRequest("", earlyErrorRequest{method: "tools/list", id: "9007199254740993", params: string(params)}.wire(t))
	req.Header.Set("Mcp-Protocol-Version", versionErrorInput())
	req.Header.Set("Mcp-Method", "tools/list")
	out := httptest.NewRecorder()
	handler.ServeHTTP(out, req)
	assertVersionDiagnostic(t, out.Body.Bytes())
	assertVersionDiagnostic(t, logs.Bytes())
	if out.Code != http.StatusBadRequest {
		t.Fatal("stateful protocol rejection changed HTTP status", out.Code)
	}
	if plaintext {
		if strings.HasPrefix(out.Header().Get("Content-Type"), "application/json") {
			t.Fatal("plaintext compatibility response became JSON")
		}
		return
	}
	var supported []string
	for _, version := range sdk.SupportedProtocolVersions() {
		if version < "2026-07-28" {
			supported = append(supported, version)
		}
	}
	assertVersionError(t, out.Body.Bytes(), sdk.CodeUnsupportedProtocolVersion, supported)
}

func TestSDKStatefulVersionDiagnosticIsPrivate(t *testing.T) {
	testSDKStatefulVersionDiagnostic(t, false)
}

// Compatibility switches are read at SDK initialization, so use a separate process.
func TestSDKStatefulVersionDiagnosticCompatibility(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSDKStatefulVersionCompatibilityHelper$", "-test.timeout=5s")
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "MCPGODEBUG=") && !strings.HasPrefix(value, "FFUUZZ_STATEFUL_DIAGNOSTIC_HELPER=") {
			cmd.Env = append(cmd.Env, value)
		}
	}
	cmd.Env = append(cmd.Env, "FFUUZZ_STATEFUL_DIAGNOSTIC_HELPER=1", "MCPGODEBUG=plaintextstatefulrejection=1,nowrapinvalidparams=1,nomethodnotfoundcodeinerror=1")
	output, err := cmd.CombinedOutput()
	assertVersionDiagnostic(t, output)
	if err != nil {
		t.Fatal("stateful diagnostic compatibility helper failed", err)
	}
}

func TestSDKStatefulVersionCompatibilityHelper(t *testing.T) {
	if os.Getenv("FFUUZZ_STATEFUL_DIAGNOSTIC_HELPER") != "1" {
		t.Skip("stateful diagnostic compatibility subprocess helper")
	}
	testSDKStatefulVersionDiagnostic(t, true)
}

// Keep fatal IO parse errors and their log messages bounded outside stdout.
func TestSDKStdioInvalidVersionDiagnosticIsPrivate(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSDKVersionDiagnosticHelper$", "-test.timeout=5s")
	cmd.Env = append(os.Environ(), "FFUUZZ_VERSION_DIAGNOSTIC_HELPER=1")
	version, err := json.Marshal(versionErrorInput())
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdin = strings.NewReader(`{"jsonrpc":` + string(version) + `,"id":9007199254740993,"method":"tools/list","params":{}}` + "\n")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatal("stdio diagnostic helper failed", err)
	}
	assertVersionDiagnostic(t, stderr.Bytes())
	if stdout.Len() != 0 || stderr.Len() == 0 {
		t.Fatal("invalid version changed stdout or lost its diagnostic", stdout.Len(), stderr.Len())
	}
}

type versionDiagnosticWriter struct{ io.Writer }

func (versionDiagnosticWriter) Close() error { return nil }

func TestSDKVersionDiagnosticHelper(t *testing.T) {
	if os.Getenv("FFUUZZ_VERSION_DIAGNOSTIC_HELPER") != "1" {
		t.Skip("stdio diagnostic subprocess helper")
	}
	server := sdk.NewServer(&sdk.Implementation{Name: "version-diagnostic", Version: "1"}, &sdk.ServerOptions{Logger: slog.New(slog.NewTextHandler(os.Stderr, nil))})
	err := server.Run(context.Background(), &sdk.IOTransport{Reader: os.Stdin, Writer: versionDiagnosticWriter{os.Stdout}, MaxLineLength: operations.MaxImportBytes + (1 << 20)})
	if err == nil {
		os.Exit(1)
	}
	fmt.Fprintln(os.Stderr, err)
	// The subprocess owns protocol stdout; suppress the test runner's PASS trailer.
	os.Exit(0)
}

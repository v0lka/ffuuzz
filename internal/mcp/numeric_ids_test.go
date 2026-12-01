package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/big"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Numeric identifiers are opaque identities, including at the int64 boundaries.
func TestSDKExactNumericIDEnvelopeAndResponse(t *testing.T) {
	for _, test := range []struct{ raw, canonical string }{
		{"9007199254740992", "9007199254740992"}, {"9007199254740993", "9007199254740993"},
		{"-9007199254740993", "-9007199254740993"}, {"9223372036854775807", "9223372036854775807"}, {"-9223372036854775808", "-9223372036854775808"},
		{"9007199254740993.0", "9007199254740993"}, {"9007199254740993e0", "9007199254740993"},
		{"922337203685477580700e-2", "9223372036854775807"}, {"-9.223372036854775808E+18", "-9223372036854775808"},
		{"1.0", "1"}, {"1e3", "1000"}, {"0.00100e3", "1"}, {"-0", "0"}, {"0e99999999999999999999999999", "0"}, {`"9007199254740993"`, `"9007199254740993"`},
	} {
		t.Run(test.raw, func(t *testing.T) {
			request, err := jsonrpc.DecodeMessage([]byte(`{"jsonrpc":"2.0","id":` + test.raw + `,"method":"ping","params":{}}`))
			if err != nil {
				t.Fatal(err)
			}
			response, err := jsonrpc.DecodeMessage([]byte(`{"jsonrpc":"2.0","id":` + test.canonical + `,"result":{}}`))
			if err != nil || request.(*jsonrpc.Request).ID != response.(*jsonrpc.Response).ID {
				t.Fatal("response cannot find the exact request", err)
			}
			wire, err := jsonrpc.EncodeMessage(request)
			if err != nil {
				t.Fatal(err)
			}
			var encoded earlyErrorResponse
			if err := json.Unmarshal(wire, &encoded); err != nil || string(encoded.ID) != test.canonical {
				t.Fatal("ID changed during encoding", string(wire), err)
			}
		})
	}
}

// A bounded rational reference independently checks decimal normalization, not its implementation.
func TestSDKNumericIDNormalizationMatchesExactRational(t *testing.T) {
	random := rand.New(rand.NewSource(47))
	for i := 0; i < 2000; i++ {
		digits := make([]byte, 1+random.Intn(28))
		digits[0] = byte('1' + random.Intn(9))
		for index := 1; index < len(digits); index++ {
			digits[index] = byte('0' + random.Intn(10))
		}
		point := random.Intn(len(digits) + 1)
		mantissa := string(digits)
		if point == 0 {
			mantissa = "0." + mantissa
		} else if point < len(digits) {
			mantissa = mantissa[:point] + "." + mantissa[point:]
		}
		if random.Intn(2) == 0 {
			mantissa = "-" + mantissa
		}
		raw := fmt.Sprintf("%se%+d", mantissa, random.Intn(81)-40)
		exact, ok := new(big.Rat).SetString(raw)
		if !ok {
			t.Fatal("invalid rational fixture", raw)
		}
		wantAccepted := exact.IsInt() && exact.Num().IsInt64()
		id, err := jsonrpc.MakeID(json.Number(raw))
		if (err == nil) != wantAccepted || wantAccepted && id.Raw() != exact.Num().Int64() {
			t.Fatal("numeric identity differs from its exact rational value", raw, id.Raw(), err)
		}
	}
}

// Invalid IDs must fail closed instead of truncating, wrapping or reflecting their value.
func TestSDKNumericIDRejectionsAndFloatCompatibility(t *testing.T) {
	for _, raw := range []string{"1.5", "9007199254740993.0000000001", "9223372036854775808", "-9223372036854775809", "9.223372036854775808e18", "1e1000000000", "1e-1000000000", "1e999999999999999999999999", "true", "[]", "{}"} {
		if _, err := jsonrpc.DecodeMessage([]byte(`{"jsonrpc":"2.0","id":` + raw + `,"method":"ping"}`)); err == nil || len(err.Error()) > 128 || len(raw) > 4 && strings.Contains(err.Error(), raw) {
			t.Fatal("invalid numeric ID was accepted or reflected", raw, err)
		}
	}
	for _, invalid := range []float64{1.5, math.NaN(), math.Inf(1), math.Inf(-1), 0x1p63, math.Nextafter(-0x1p63, math.Inf(-1))} {
		if _, err := jsonrpc.MakeID(invalid); err == nil {
			t.Fatal("invalid caller float was truncated", invalid)
		}
	}
	for _, valid := range []float64{0, -0x1p63, math.Nextafter(0x1p63, 0), 1000} {
		if id, err := jsonrpc.MakeID(valid); err != nil || id.Raw() != int64(valid) {
			t.Fatal("valid float caller changed", valid, id, err)
		}
	}
	for _, raw := range []string{`{"jsonrpc":"2.0","method":"ping"}`, `{"jsonrpc":"2.0","id":null,"method":"ping"}`} {
		msg, err := jsonrpc.DecodeMessage([]byte(raw))
		if err != nil || msg.(*jsonrpc.Request).IsCall() {
			t.Fatal("notification semantics changed", err)
		}
	}
}

// Both HTTP versions and IO framing must return the numeric token without rounding.
func TestSDKNumericIDsThroughHTTP(t *testing.T) {
	for _, version := range []string{"2025-11-25", "2026-07-28"} {
		t.Run(version, func(t *testing.T) {
			s, _, _, _ := fixture(t)
			entered := observeEarlyDispatch(s)
			token := strings.Repeat("numeric-id-token-", 3)
			handler := s.HTTP(token, nil)
			for _, id := range []string{"9007199254740993", "-9007199254740993", "9223372036854775807", "-9223372036854775808"} {
				params, err := json.Marshal(map[string]any{"_meta": earlyErrorMeta(version)})
				if err != nil {
					t.Fatal(err)
				}
				req := controlHTTPRequest(token, earlyErrorRequest{method: "tools/list", id: id, params: string(params)}.wire(t))
				req.Header.Set("MCP-Protocol-Version", version)
				req.Header.Set("Mcp-Method", "tools/list")
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, req)
				if response.Code != http.StatusOK {
					t.Fatal("HTTP request rejected", response.Code, response.Body.String())
				}
				messages := earlyHTTPMessages(t, response.Body.Bytes())
				var reply earlyErrorResponse
				if len(messages) != 1 || json.Unmarshal(messages[0], &reply) != nil || string(reply.ID) != id || reply.Error != nil {
					t.Fatal("HTTP ID correlation changed", response.Body.String())
				}
			}
			// Invalid identities stop before dispatch without reflecting their numeric token.
			before := entered.Load()
			for _, id := range []string{"1.5", "9223372036854775808", strings.Repeat("9", 16<<10)} {
				req := controlHTTPRequest(token, earlyErrorRequest{method: "tools/list", id: id, params: `{}`}.wire(t))
				req.Header.Set("MCP-Protocol-Version", version)
				req.Header.Set("Mcp-Method", "tools/list")
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, req)
				if response.Code != http.StatusBadRequest || response.Body.Len() > 128 || len(id) > 4 && strings.Contains(response.Body.String(), id) {
					t.Fatal("invalid ID escaped its protocol boundary", response.Code, response.Body.Len())
				}
			}
			if entered.Load() != before {
				t.Fatal("invalid ID reached application dispatch")
			}
		})
	}
}

// Supported legacy batches must retain adjacent large identifiers as two distinct calls.
func TestSDKLegacyBatchKeepsAdjacentNumericIDs(t *testing.T) {
	s, _, _, _ := fixture(t)
	token := strings.Repeat("numeric-id-token-", 3)
	handler := s.HTTP(token, nil)
	ids := []string{"9007199254740992", "9007199254740993"}
	first := earlyErrorRequest{method: "tools/list", id: ids[0], params: `{}`}.wire(t)
	second := earlyErrorRequest{method: "tools/list", id: ids[1], params: `{}`}.wire(t)
	req := controlHTTPRequest(token, "["+first+","+second+"]")
	req.Header.Set("MCP-Protocol-Version", "2025-03-26")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatal("supported batch was rejected", response.Code, response.Body.String())
	}
	seen := map[string]bool{}
	for _, message := range earlyHTTPMessages(t, response.Body.Bytes()) {
		var reply earlyErrorResponse
		if err := json.Unmarshal(message, &reply); err != nil || reply.Error != nil || seen[string(reply.ID)] {
			t.Fatal("batch lost an independent call", err, string(message))
		}
		seen[string(reply.ID)] = true
	}
	if len(seen) != 2 || !seen[ids[0]] || !seen[ids[1]] {
		t.Fatal("batch IDs were rounded or conflated", seen)
	}
}

type numericIDPeer struct {
	writer *io.PipeWriter
	reader *bufio.Reader
}

func newNumericIDPeer(t *testing.T, server *sdk.Server) *numericIDPeer {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	inputR, inputW := io.Pipe()
	outputR, outputW := io.Pipe()
	closePipes := func() { _ = inputR.Close(); _ = inputW.Close(); _ = outputR.Close(); _ = outputW.Close() }
	stop := context.AfterFunc(ctx, closePipes)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.Run(ctx, &sdk.IOTransport{Reader: inputR, Writer: outputW})
	}()
	t.Cleanup(func() {
		cancel()
		stop()
		closePipes()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("numeric ID stdio session did not drain")
		}
	})
	peer := &numericIDPeer{writer: inputW, reader: bufio.NewReader(outputR)}
	peer.send(t, `{"jsonrpc":"2.0","id":"initialize","method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"numeric-id-test","version":"1"}}}`)
	peer.read(t)
	peer.send(t, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	return peer
}

func (p *numericIDPeer) send(t *testing.T, raw string) {
	t.Helper()
	if _, err := fmt.Fprintln(p.writer, raw); err != nil {
		t.Fatal(err)
	}
}

func (p *numericIDPeer) read(t *testing.T) []byte {
	t.Helper()
	wire, err := p.reader.ReadBytes('\n')
	if err != nil {
		t.Fatal("missing stdio message", err)
	}
	return wire
}

// Adjacent IDs must remain independent, and cancellation must identify only its exact call.
func TestSDKNumericIDCancellationAndParameterTypes(t *testing.T) {
	s, _, _, _ := fixture(t)
	entered, cancelled := make(chan string, 2), make(chan string, 2)
	firstReleased := make(chan struct{})
	s.SDK.AddTool(&sdk.Tool{Name: "wait_exact_id", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var args map[string]any
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return nil, err
		}
		label := args["label"].(string)
		// Ordinary typed MCP decoding must still use float64 in arbitrary metadata.
		if _, ok := req.Params.Meta["number"].(float64); !ok {
			return nil, fmt.Errorf("ordinary metadata number type changed")
		}
		entered <- label
		select {
		case <-ctx.Done():
			cancelled <- label
			return nil, ctx.Err()
		case <-firstReleased:
			return &sdk.CallToolResult{}, nil
		}
	})
	peer := newNumericIDPeer(t, s.SDK)
	for index, id := range []string{"9007199254740992", "9007199254740993"} {
		peer.send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"method":"tools/call","params":{"name":"wait_exact_id","arguments":{"label":"%d"},"_meta":{"number":1.5}}}`, id, index))
		select {
		case got := <-entered:
			if got != fmt.Sprint(index) {
				t.Fatal("request ID collision or unexpected dispatch", got)
			}
		case <-time.After(time.Second):
			t.Fatal("call did not enter independently")
		}
	}
	// A fractional spelling must not be truncated into an unrelated live call.
	peer.send(t, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":9007199254740992.5}}`)
	peer.send(t, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":9007199254740993}}`)
	select {
	case label := <-cancelled:
		if label != "1" {
			t.Fatal("cancelled adjacent request", label)
		}
	case <-time.After(time.Second):
		t.Fatal("exact numeric cancellation did not reach its call")
	}
	var reply earlyErrorResponse
	if err := json.Unmarshal(peer.read(t), &reply); err != nil || string(reply.ID) != "9007199254740993" || reply.Error == nil {
		t.Fatal("cancelled response lost its exact identity", err)
	}
	select {
	case label := <-cancelled:
		t.Fatal("one cancellation affected both IDs", label)
	default:
	}
	close(firstReleased)
	reply = earlyErrorResponse{}
	if err := json.Unmarshal(peer.read(t), &reply); err != nil || string(reply.ID) != "9007199254740992" || reply.Error != nil {
		t.Fatal("independent call was canceled", err)
	}
}

// A response's numeric spelling may differ while its identity still matches the call.
func TestSDKStdioResponseCorrelationAcceptsIntegerExponent(t *testing.T) {
	s, _, _, _ := fixture(t)
	s.SDK.AddTool(&sdk.Tool{Name: "ping_peer", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{}, req.Session.Ping(ctx, nil)
	})
	peer := newNumericIDPeer(t, s.SDK)
	peer.send(t, `{"jsonrpc":"2.0","id":9223372036854775807,"method":"tools/call","params":{"name":"ping_peer","arguments":{}}}`)
	var ping struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if err := json.Unmarshal(peer.read(t), &ping); err != nil || ping.Method != "ping" || !bytes.Equal(ping.ID, []byte("1")) {
		t.Fatal("server did not issue expected ping", err, ping)
	}
	peer.send(t, `{"jsonrpc":"2.0","id":1e0,"result":{}}`)
	var reply earlyErrorResponse
	if err := json.Unmarshal(peer.read(t), &reply); err != nil || string(reply.ID) != "9223372036854775807" || reply.Error != nil {
		t.Fatal("equivalent response ID did not settle the outgoing call", err)
	}
}

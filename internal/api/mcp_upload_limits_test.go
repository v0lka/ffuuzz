package api

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/mcp"
	"ffuuzz/internal/operations"
)

// Exercise the SDK's actual body reader for fixed-length and chunked uploads.
func TestMCPUploadDeadlineBoundsIncompleteBodies(t *testing.T) {
	service := operations.NewEphemeral(operations.Config{})
	defer func() { _ = service.Close(context.Background()) }()
	token := strings.Repeat("t", 32)
	server := httptest.NewServer(limitRequestBodies(mcp.New(service).HTTP(token, nil), 75*time.Millisecond))
	defer server.Close()
	for _, framing := range []string{"Content-Length: 20\r\n\r\n{", "Transfer-Encoding: chunked\r\n\r\n1\r\n{\r\n"} {
		conn, err := net.Dial("tcp", strings.TrimPrefix(server.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		_, err = fmt.Fprintf(conn, "POST /mcp HTTP/1.1\r\nHost: localhost\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nAccept: application/json, text/event-stream\r\nConnection: close\r\n%s", token, framing)
		if err != nil {
			_ = conn.Close()
			t.Fatal(err)
		}
		response, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			_ = conn.Close()
			t.Fatal("incomplete MCP upload kept its connection open", err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		_ = conn.Close()
		if response.StatusCode < 400 || response.StatusCode >= 500 {
			t.Fatal("incomplete upload was not rejected", response.StatusCode)
		}
	}
}

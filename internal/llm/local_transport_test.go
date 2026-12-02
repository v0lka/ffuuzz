package llm

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func providerHTTPClient(timeout time.Duration) *http.Client {
	return providerHTTPClientWithTransport(timeout, nil)
}

// Cancellation is checked by the standard dialer, without a local-only destination gate.
func TestConfiguredModelTransportAdmitsExternalDestinations(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	transport := newProviderHTTPTransport()
	for _, address := range []string{"api.example.invalid:443", "192.168.1.1:1234", "[::2]:1234"} {
		conn, err := transport.DialContext(ctx, "tcp", address)
		if conn != nil {
			_ = conn.Close()
			t.Fatal("canceled request connected")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatal("destination rejected before normal dial cancellation", err)
		}
	}
	if transport.Proxy != nil || transport.DialTLSContext != nil || transport.TLSClientConfig != nil && transport.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("provider network protections changed")
	}
}

func TestLocalProviderIgnoresInheritedNetworkRouting(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "local")
	}))
	defer server.Close()
	previous := http.DefaultTransport
	custom := previous.(*http.Transport).Clone()
	custom.Proxy = func(*http.Request) (*url.URL, error) {
		t.Error("inherited proxy was used")
		return url.Parse("http://external.example")
	}
	custom.DialTLSContext = func(context.Context, string, string) (net.Conn, error) {
		t.Error("inherited TLS routing was used")
		return nil, context.Canceled
	}
	http.DefaultTransport = custom
	t.Cleanup(func() { http.DefaultTransport = previous })
	client := providerHTTPClient(time.Second)
	transport := client.Transport.(boundedProviderTransport).base.(*http.Transport)
	defer transport.CloseIdleConnections()
	if transport.DialTLSContext != nil {
		t.Fatal("custom TLS routing was inherited")
	}
	response, err := client.Get(strings.Replace(server.URL, "127.0.0.1", "localhost", 1))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	if err != nil || string(data) != "local" {
		t.Fatal("local connection did not reach the intended server", err)
	}
}

package llm

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"time"

	"ffuuzz/internal/model"
)

const maxProviderResponseBytes = 1 << 20

// Profiles share only the connection pool; client timeouts and wrappers stay local.
func providerHTTPClientWithTransport(timeout time.Duration, transport *http.Transport) *http.Client {
	if transport == nil {
		transport = newProviderHTTPTransport()
	}
	return &http.Client{
		Transport: boundedProviderTransport{base: transport}, Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Own routing and TLS settings rather than inheriting global proxy or dial hooks.
func newProviderHTTPTransport() *http.Transport {
	return &http.Transport{
		DialContext:       (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2: true,
		MaxIdleConns:      100, IdleConnTimeout: 90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second, ExpectContinueTimeout: time.Second,
		MaxResponseHeaderBytes: 32 << 10,
	}
}

// Buffer one bounded response before handing it to an SDK decoder.
type boundedProviderTransport struct{ base http.RoundTripper }

func (t boundedProviderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, providerError(req.Context(), err)
	}
	// Never expose provider error bodies, URLs or request content to callers.
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		code := "LLM_REQUEST_FAILED"
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			code = "LLM_AUTH_FAILED"
		case http.StatusTooManyRequests:
			code = "LLM_RATE_LIMITED"
		case http.StatusNotFound:
			code = "LLM_MODEL_UNAVAILABLE"
		default:
			if resp.StatusCode >= 500 {
				code = "LLM_UNAVAILABLE"
			}
		}
		return nil, &model.LLMError{Code: code}
	}
	if resp.ContentLength > maxProviderResponseBytes {
		_ = resp.Body.Close()
		return nil, errors.New("llm provider response exceeds size limit")
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxProviderResponseBytes+1))
	_ = resp.Body.Close()
	if readErr != nil {
		return nil, providerError(req.Context(), readErr)
	}
	if len(data) > maxProviderResponseBytes {
		return nil, errors.New("llm provider response exceeds size limit")
	}
	resp.Body = io.NopCloser(bytes.NewReader(data))
	return resp, nil
}

// Preserve cancellation identity while stripping SDK errors containing remote data.
func providerError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	var known *model.LLMError
	if errors.As(err, &known) {
		return known
	}
	var protocol *agentResponseError
	if errors.As(err, &protocol) {
		return protocol
	}
	var networkError *net.OpError
	if errors.As(err, &networkError) {
		return &model.LLMError{Code: "LLM_UNAVAILABLE"}
	}
	return &model.LLMError{Code: "LLM_REQUEST_FAILED"}
}

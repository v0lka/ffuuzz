// Package replayer sends mutated HTTP requests to the target and collects responses.
package replayer

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"ffuuzz/internal/httputil"
	"ffuuzz/internal/logging"
	"ffuuzz/internal/model"
	"ffuuzz/internal/stateful"
	"ffuuzz/internal/traffic"
)

// ExchangeResult aliases the shared HTTP execution contract for compatibility.
type ExchangeResult = model.ExchangeResult

var ErrTargetScope = errors.New("replay URL is outside the selected target")

const (
	PhaseBeforeRequest   = model.PhaseBeforeRequest
	PhaseResponseHeaders = model.PhaseResponseHeaders
	PhaseResponseBody    = model.PhaseResponseBody
)

// Replayer replays exchanges against a target, optionally using a WorkerContext
// for stateful operations (cookies, variables).
type Replayer struct {
	DefaultClient *http.Client
	logger        zerolog.Logger
	Traffic       *TrafficPolicy          // configure before any replay starts
	Responses     *ResponseBudget         // immutable runtime-wide memory admission
	Requests      model.HTTPRequestLimits // immutable per-run request bounds
}

// New creates a Replayer with a default HTTP client.
func New(client *http.Client, logger zerolog.Logger) *Replayer {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second, Transport: replayTransport}
	}
	return &Replayer{DefaultClient: client, logger: logger, Responses: NewResponseBudget(DefaultResponseMemory)}
}

// ReplayExchange sends a single exchange and returns the result.
func (r *Replayer) ReplayExchange(ctx context.Context, ex model.Exchange, baseURL string, wctx *WorkerContext) (result ExchangeResult) {
	if r.Traffic != nil && r.Traffic.Completed != nil {
		defer func() { r.Traffic.Completed(result) }()
	}
	beforeReplay := model.CloneExchange(model.Exchange{Request: ex.Request}).Request
	defer func() { result.RequestBeforeReplay = &beforeReplay }()
	ex = model.CloneExchange(ex)
	limits := replayRequestLimits(r.Requests)
	// Validate and decode once; stateful preparation returns the bytes it owns.
	var bodyBytes []byte
	var err error
	if wctx != nil {
		bodyBytes, err = wctx.prepareRequest(&ex, limits)
	} else {
		if ex.ReplayState != nil && (len(ex.ReplayState.Bindings) > 0 || len(ex.ReplayState.ExpectedSources) > 0) {
			err = stateful.ErrUnresolved
		} else {
			bodyBytes, err = decodeRequestBody(ex.Request, limits.MaxBodyLen)
		}
	}
	if err == nil {
		err = checkRequestFields(ex.Request, limits)
	}
	if err != nil {
		r.Traffic.observe(RequestEvent{Rejected: true})
		return ExchangeResult{Exchange: ex, Err: err, FailurePhase: PhaseBeforeRequest, ContextErr: ctx.Err()}
	}

	// Keep the configured origin independent of untrusted paths and substitutions.
	target, targetErr := url.Parse(baseURL)
	// Historical artifacts can contain userinfo, but a suffix delimiter would
	// consume the appended request path regardless of its parsed value.
	if strings.ContainsAny(baseURL, "?#") {
		targetErr = ErrTargetScope
	}

	// Build URL
	fullURL := httputil.RequestURL(baseURL, ex.Request.Path, ex.Request.Query, ex.Request.ForceQuery)

	// The body stays private to this request, including redirects via GetBody.
	var bodyReader io.Reader
	if len(bodyBytes) > 0 {
		bodyReader = bytes.NewReader(bodyBytes)
	}

	req, err := http.NewRequestWithContext(ctx, ex.Request.Method, fullURL, bodyReader)
	if err != nil {
		r.Traffic.observe(RequestEvent{Rejected: true})
		return ExchangeResult{Exchange: ex, Err: err, FailurePhase: PhaseBeforeRequest, ContextErr: ctx.Err()}
	}

	if targetErr != nil || !sameReplayTarget(target, req.URL) {
		r.Traffic.observe(RequestEvent{Rejected: true})
		return ExchangeResult{Exchange: ex, Err: ErrTargetScope, FailurePhase: PhaseBeforeRequest, ContextErr: ctx.Err()}
	}

	// Set headers
	for k, vv := range ex.Request.Headers {
		for _, v := range vv {
			req.Header.Add(k, v)
		}
	}

	// Remove any explicit Accept-Encoding so Go's net/http transport sets
	// it to "gzip" automatically and transparently decompresses gzipped
	// response bodies. Forcing "identity" (or passing through a recorded
	// "gzip, deflate, br") leaves compressed bytes in the response body,
	// which then bypass anomaly detectors and confuse analysts inspecting
	// the saved exchange.
	req.Header.Del("Accept-Encoding")

	// Choose client
	client := r.DefaultClient
	if wctx != nil && wctx.Client != nil {
		client = wctx.Client
	}
	client = scopedReplayClient(client, target)
	if guard := traffic.HTTPGuardFromContext(ctx); guard != nil {
		// Task scope describes the direct target. Ambient proxy configuration
		// must not silently send its requests or credentials to another origin.
		transport := client.Transport
		if transport == nil {
			transport = http.DefaultTransport
		}
		if direct, ok := transport.(*http.Transport); ok {
			// Runtime replay transports already use replayProxy and retain their
			// shared direct pool. Unknown injected proxy policies are isolated.
			if direct.Proxy != nil && !usesReplayProxy(direct.Proxy) {
				copyTransport := direct.Clone()
				copyTransport.Proxy = nil
				client.Transport = copyTransport
				defer copyTransport.CloseIdleConnections()
			}
		}
		previous := client.CheckRedirect
		client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			// Task redirects require an explicit server policy. Existing replay
			// origin restrictions remain authoritative even if it permits one.
			if guard.CheckRedirect == nil {
				return http.ErrUseLastResponse
			}
			if err := guard.CheckRedirect(req, via); err != nil {
				if err == http.ErrUseLastResponse {
					return err
				}
				return traffic.WrapHTTPGuardError(err)
			}
			return previous(req, via)
		}
	}
	if ex.ReplayState != nil && ex.ReplayState.SuppressCookies && client.Jar != nil {
		// Copy the client for this probe; other steps keep their worker's jar.
		isolated := *client
		isolated.Jar = nil
		client = &isolated
	}
	if ex.ReplayState != nil && ex.ReplayState.StopRedirect {
		isolated := *client
		isolated.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &isolated
	}

	if ex.Request.HTTP1Framing != "" {
		transport, err := newFramingTransport(client.Transport, ex.Request.HTTP1Framing, limits, len(target.EscapedPath()))
		if err != nil {
			r.Traffic.observe(RequestEvent{Rejected: true})
			return ExchangeResult{Exchange: ex, Err: err, FailurePhase: PhaseBeforeRequest, ContextErr: ctx.Err()}
		}
		isolated := *client
		isolated.Transport = transport
		// A framing probe has exactly one request and one dedicated connection.
		isolated.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &isolated
	}

	// Trace callbacks can run on transport goroutines. A timeout before the
	// request was written is infrastructure failure, not evidence about the target.
	var sent atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GetConn: func(string) { sent.Store(false) },
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				sent.Store(true)
			}
		},
	}))
	requestTimeout := client.Timeout
	var budget *replayBudget
	if r.Traffic != nil || traffic.HTTPGuardFromContext(ctx) != nil {
		budget = newReplayBudget(req.Context(), requestTimeout)
		defer budget.close()
		req = req.WithContext(budget.ctx)
		isolated := *client
		isolated.Timeout = 0 // the active budget excludes campaign queue waits
		transport := isolated.Transport
		if transport == nil {
			transport = http.DefaultTransport
		}
		isolated.Transport = &pacedTransport{base: transport, policy: r.Traffic, budget: budget, resetSent: func() { sent.Store(false) }}
		client = &isolated
	}
	start := time.Now()
	elapsed := func() int64 {
		if budget != nil {
			return budget.elapsed(start)
		}
		return time.Since(start).Milliseconds()
	}
	credentials := req.Header.Get("Cookie") != "" || req.Header.Get("Authorization") != ""
	if client.Jar != nil && len(client.Jar.Cookies(req.URL)) > 0 {
		credentials = true
	}
	resp, err := client.Do(req)
	err = responseHeaderLimitError(err)
	if budget != nil {
		err = budget.normalize(err, ctx)
	}

	if err != nil {
		phase := PhaseBeforeRequest
		if sent.Load() {
			phase = PhaseResponseHeaders
		}
		// Keep transport failures diagnosable without exposing URL credentials or queries.
		r.logger.Debug().Err(logging.ErrorForLog(err)).
			Str("url", logging.URLForLog(fullURL)).Str("phase", phase).
			Bool("request_sent", sent.Load()).Int64("duration_ms", elapsed()).
			Msg("replay request failed")
		return ExchangeResult{
			Exchange:        ex,
			CredentialsSent: credentials,
			DurationMs:      elapsed(),
			Err:             err,
			RequestSent:     sent.Load(), FailurePhase: phase,
			TimeoutMs: requestTimeout.Milliseconds(), ContextErr: ctx.Err(),
		}
	}
	defer func() { _ = resp.Body.Close() }()

	capture := r.readResponse(ctx, resp.Header, resp.Body)
	err = responseHeaderLimitError(capture.err)
	if budget != nil {
		err = budget.normalize(err, ctx)
	}
	if err != nil {
		r.Traffic.observe(RequestEvent{BodyError: true})
	}
	if err != nil {
		r.logger.Debug().Err(logging.ErrorForLog(err)).Str("url", logging.URLForLog(fullURL)).Str("phase", capture.phase).Msg("capture response failed")
	}

	// Store manual cookies for the final response URL.
	if wctx != nil && (ex.ReplayState == nil || !ex.ReplayState.SuppressCookies) {
		if client.Jar != wctx.CookieJar && resp.Request != nil {
			wctx.UpdateCookies(resp, resp.Request.URL)
		}
	}

	phase := ""
	if err != nil {
		phase = capture.phase
	}
	return ExchangeResult{
		Exchange:        ex,
		CredentialsSent: credentials,
		StatusCode:      resp.StatusCode,
		RespHeaders:     capture.headers,
		RespBody:        capture.body,
		ReleaseResponse: capture.release,
		BodyTruncated:   capture.truncated,
		DurationMs:      elapsed(),
		Err:             err,
		RequestSent:     true, FailurePhase: phase,
		TimeoutMs: requestTimeout.Milliseconds(), ContextErr: ctx.Err(),
	}
}

// ReplayIsolatedSession owns per-observation state for triage and control replay.
func (r *Replayer) ReplayIsolatedSession(ctx context.Context, session model.RecordingSession, baseURL string, budget time.Duration, rules []model.ResponseExtractionRule) ([]model.ExchangeResult, error) {
	worker := NewWorkerContext(budget, r.logger)
	// Preserve the configured transport while isolating cookies and the timeout.
	if r.DefaultClient != nil {
		client := *r.DefaultClient
		client.Jar, client.Timeout = worker.CookieJar, budget
		worker.Client = &client
	}
	return r.ReplaySession(ctx, session, baseURL, worker, rules)
}

// ReplaySession replays all exchanges in a session sequentially.
func (r *Replayer) ReplaySession(ctx context.Context, session model.RecordingSession, baseURL string, wctx *WorkerContext, extractionRules []ExtractionRule) ([]ExchangeResult, error) {
	// Fail before the first request, including reproduction of saved artifacts.
	preparedRules, err := prepareExtractionRules(extractionRules)
	if err != nil {
		return nil, err
	}
	// Each observation has a smaller combined header/body retention budget.
	ctx = context.WithValue(ctx, responseSessionKey{}, NewResponseBudget(MaxSessionResponseMemory))
	results := make([]ExchangeResult, 0, len(session.Entries))
	// Rebuild live producer state on every control, confirmation, and reproduction.
	var state *stateful.Runtime
	for _, ex := range session.Entries {
		if ex.ReplayState != nil && (len(ex.ReplayState.Bindings) > 0 || len(ex.ReplayState.ExpectedSources) > 0) {
			var err error
			state, err = stateful.NewRuntime(session.Entries)
			if err != nil {
				return nil, err
			}
			if wctx == nil {
				wctx = NewWorkerContext(r.DefaultClient.Timeout, r.logger)
				client := *r.DefaultClient
				client.Jar = wctx.CookieJar
				wctx.Client = &client
			}
			previous := wctx.state
			wctx.state = state
			defer func() { wctx.state = previous }()
			break
		}
	}

	for _, ex := range session.Entries {
		select {
		case <-ctx.Done():
			return results, ctx.Err()
		default:
		}

		result := r.ReplayExchange(ctx, ex, baseURL, wctx)
		results = append(results, result)
		// Keep bounded complete response scalars; failed producers clear old values.
		if state != nil && ex.ReplayState != nil {
			response := model.ResponseData{Status: result.StatusCode, Headers: result.RespHeaders,
				BodyTruncated: result.Err != nil || !result.RequestSent || result.BodyTruncated || len(result.RespBody) > stateful.MaxBodyBytes}
			if !response.BodyTruncated {
				response.BodyB64 = base64.StdEncoding.EncodeToString(result.RespBody)
			}
			state.Capture(ex.ReplayState.Step, response)
		}
		var guarded *traffic.HTTPGuardError
		if errors.As(result.Err, &guarded) {
			return results, result.Err
		}
		// A known exploration prefix must succeed before its next action is attempted.
		if ex.ReplayState != nil && ex.ReplayState.StopOnFailure && (result.Err != nil || !result.RequestSent || result.BodyTruncated || result.StatusCode < 200 || result.StatusCode >= 300 || state != nil && !state.ProducerReady(ex.ReplayState.Step)) {
			return results, nil
		}

		// Extract variables from the response for subsequent requests
		if wctx != nil && (result.Err == nil || result.BodyTruncated) && len(preparedRules) > 0 {
			// Build a minimal http.Response for extraction using actual response headers
			resp := &http.Response{
				StatusCode: result.StatusCode,
				Header:     result.RespHeaders,
			}
			if resp.Header == nil {
				resp.Header = make(http.Header)
			}
			if err := wctx.extractVariables(resp, result.RespBody, preparedRules, result.Err == nil && !result.BodyTruncated); err != nil {
				return results, err
			}
		}

		// Stop on error if it's a hard failure (timeout/connection error)
		if result.Err != nil {
			break
		}
	}

	return results, nil
}

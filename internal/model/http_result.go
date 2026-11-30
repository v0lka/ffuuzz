package model

import (
	"errors"
	"net/http"
)

// Local capture limits are not negative observations about the target.
var ErrResponseMemory = errors.New("replay response memory budget exhausted")
var ErrResponseHeadersTooLarge = errors.New("replay response headers exceed capture limit")

// Indeterminate parser failures cannot establish the absence of a target criterion.
var ErrResponseCaptureIncomplete = errors.New("replay response capture incomplete")

// ExchangeResult holds the outcome of replaying a single exchange.
type ExchangeResult struct {
	Exchange Exchange // the exchange as sent (after substitutions)
	// RequestBeforeReplay is the private generated candidate before substitutions.
	// It already includes mutations and owns its mutable fields independently.
	RequestBeforeReplay *RequestData `json:"-"`
	StatusCode          int
	RespHeaders         http.Header
	RespBody            []byte
	ReleaseResponse     func() `json:"-"` // shared, idempotent lease for retained response memory
	DurationMs          int64
	Err                 error
	RequestSent         bool   // a complete request was written, or response headers arrived
	FailurePhase        string // before_request, response_headers or response_body
	TimeoutMs           int64  // configured client budget, including reading the response body
	ContextErr          error  // caller cancellation/deadline, distinct from the client's timeout
	BodyTruncated       bool   // response exceeded the replay body limit
	CredentialsSent     bool   // Cookie or Authorization on the initial request
}

const (
	PhaseBeforeRequest   = "before_request"
	PhaseResponseHeaders = "response_headers"
	PhaseResponseBody    = "response_body"
)

// ResponseExtractionRule preserves the original replay shape used in baseline keys.
// Adding JSON tags would invalidate previously persisted baseline identities.
type ResponseExtractionRule struct {
	Name   string // variable name
	Source string // "body" or "header"
	Header string // header name (if Source == "header")
	Regex  string // regex with a capture group
}

// ReleaseExchangeResults ends ownership after detection, confirmation or publication.
func ReleaseExchangeResults(results []ExchangeResult) {
	for i := range results {
		results[i].Release()
	}
}

// RetainedResponseBytes counts owned payload capacity and conservative header containers.
// Header capture owns exact-length slices and independent key/value strings.
func (r ExchangeResult) RetainedResponseBytes() int {
	n := cap(r.RespBody)
	if r.RespHeaders != nil {
		n += 64 // Header map bookkeeping is charged even for empty values.
	}
	for name, values := range r.RespHeaders {
		n += 128 + len(name) + 32*len(values)
		for _, value := range values {
			n += len(value)
		}
	}
	return n
}

// ResponseCaptureLimited distinguishes local capture ceilings from target failures.
func (r ExchangeResult) ResponseCaptureLimited() bool {
	return r.BodyTruncated || errors.Is(r.Err, ErrResponseMemory) || errors.Is(r.Err, ErrResponseHeadersTooLarge)
}

// Copies share an idempotent release; callers must stop using headers and body first.
func (r *ExchangeResult) Release() {
	if r.ReleaseResponse == nil {
		return
	}
	r.ReleaseResponse()
	r.ReleaseResponse = nil
	r.RespBody = nil
	r.RespHeaders = nil
}

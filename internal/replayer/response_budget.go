package replayer

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"

	"ffuuzz/internal/model"
)

const DefaultResponseMemory = 256 << 20
const MaxSessionResponseMemory = 32 << 20

var ErrResponseMemory = model.ErrResponseMemory

// ResponseBudget accounts owned headers and body capacity, including overlapping growth.
// Campaigns and reproduction share one runtime-owned instance.
type ResponseBudget struct {
	mu          sync.Mutex
	limit, used int
}

func NewResponseBudget(limit int) *ResponseBudget { return &ResponseBudget{limit: limit} }
func (b *ResponseBudget) reserve(n int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n < 0 || n > b.limit-b.used {
		return false
	}
	b.used += n
	return true
}
func (b *ResponseBudget) release(n int) { b.mu.Lock(); b.used -= n; b.mu.Unlock() }
func (b *ResponseBudget) Used() int     { b.mu.Lock(); defer b.mu.Unlock(); return b.used }

type responseSessionKey struct{}

// Capture data and failure provenance travel with one existing response lease.
type capturedResponse struct {
	headers   http.Header
	body      []byte
	release   func()
	truncated bool
	phase     string
	err       error
}

// Retained headers own their strings instead of pinning transport parsing buffers.
func cloneResponseHeaders(headers http.Header) http.Header {
	if headers == nil {
		return nil
	}
	owned := make(http.Header, len(headers))
	for name, values := range headers {
		if values == nil {
			owned[strings.Clone(name)] = nil
			continue
		}
		copied := make([]string, len(values))
		for i, value := range values {
			copied[i] = strings.Clone(value)
		}
		owned[strings.Clone(name)] = copied
	}
	return owned
}

// One lease owns headers and body; buffer growth never allocates before admission.
func (r *Replayer) readResponse(ctx context.Context, headers http.Header, input io.Reader) (capture capturedResponse) {
	const bodyLimit = 8 << 20
	budget := r.Responses
	if budget == nil {
		budget = NewResponseBudget(DefaultResponseMemory)
	}
	session, _ := ctx.Value(responseSessionKey{}).(*ResponseBudget)
	if session == nil {
		session = NewResponseBudget(MaxSessionResponseMemory)
	}
	var body []byte
	headerBytes := 0
	capture.release = sync.OnceFunc(func() {
		budget.release(headerBytes + cap(body))
		session.release(headerBytes + cap(body))
	})
	if capture.err = ctx.Err(); capture.err != nil {
		capture.phase = PhaseResponseHeaders
		return capture
	}
	// Reserve the whole header map before cloning; partial maps are never evidence.
	n := (model.ExchangeResult{RespHeaders: headers}).RetainedResponseBytes()
	if !budget.reserve(n) {
		capture.err, capture.phase = ErrResponseMemory, PhaseResponseHeaders
		return capture
	}
	if !session.reserve(n) {
		budget.release(n)
		capture.err, capture.phase = ErrResponseMemory, PhaseResponseHeaders
		return capture
	}
	headerBytes = n
	capture.headers = cloneResponseHeaders(headers)
	capture.phase = PhaseResponseBody
	// HEAD/204 and known empty responses need no body reservation.
	if input == http.NoBody {
		return capture
	}
	defer func() { capture.body = body }()
	emptyReads := 0
	for {
		if capture.err = ctx.Err(); capture.err != nil {
			return capture
		}
		if len(body) == cap(body) {
			next := min(max(4096, cap(body)*2), bodyLimit+1)
			next = min(next, MaxSessionResponseMemory-session.Used()+cap(body))
			if next <= cap(body) || !budget.reserve(next) {
				capture.err, capture.truncated = ErrResponseMemory, true
				return capture
			}
			if !session.reserve(next - cap(body)) {
				budget.release(next)
				capture.err, capture.truncated = ErrResponseMemory, true
				return capture
			}
			grown := make([]byte, len(body), next)
			copy(grown, body)
			budget.release(cap(body))
			body = grown
		}
		n, err := input.Read(body[len(body):cap(body)])
		body = body[:len(body)+n]
		if len(body) > bodyLimit {
			body = body[:bodyLimit]
			capture.truncated = true
			return capture
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				capture.err = err
			}
			return capture
		}
		if n == 0 {
			emptyReads++
			if emptyReads >= 100 {
				capture.err = io.ErrNoProgress
				return capture
			}
		} else {
			emptyReads = 0
		}
	}
}

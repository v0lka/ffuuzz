package replayer

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

type budgetTransport func(*http.Request) (*http.Response, error)

func (f budgetTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A session cannot retain every large response, and incomplete bytes are never complete evidence.
func TestResponseMemoryBoundsSessionAndReleasesCopies(t *testing.T) {
	rep := New(&http.Client{Transport: budgetTransport(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(strings.Repeat("x", 1<<20))), Request: req}, nil
	})}, zerolog.Nop())
	session := model.RecordingSession{}
	for range 40 {
		session.Entries = append(session.Entries, model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}})
	}
	results, err := rep.ReplaySession(context.Background(), session, "http://example.test", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) >= 40 || !results[len(results)-1].ResponseCaptureLimited() || results[len(results)-1].Err != ErrResponseMemory {
		t.Fatalf("unbounded or complete session: %d", len(results))
	}
	if used := rep.Responses.Used(); used > MaxSessionResponseMemory || used == 0 {
		t.Fatal(used)
	}
	copyResults := append([]model.ExchangeResult(nil), results...)
	model.ReleaseExchangeResults(results)
	model.ReleaseExchangeResults(copyResults)
	if used := rep.Responses.Used(); used != 0 {
		t.Fatal("response reservation leaked", used)
	}
}

// Concurrent observations and separate adapters contend for the same runtime capacity.
func TestResponseMemoryRetainsReservationUntilConsumerRelease(t *testing.T) {
	budget := NewResponseBudget(24 << 10)
	a, b := New(nil, zerolog.Nop()), New(nil, zerolog.Nop())
	a.Responses = budget
	b.Responses = budget
	first := a.readResponse(context.Background(), nil, strings.NewReader(strings.Repeat("x", 12<<10)))
	if first.err != nil || first.truncated || len(first.body) != 12<<10 {
		t.Fatal(len(first.body), first.truncated, first.err)
	}
	second := b.readResponse(context.Background(), nil, strings.NewReader(strings.Repeat("y", 12<<10)))
	if second.err != ErrResponseMemory || !second.truncated {
		t.Fatal("shared limit bypassed", second.err)
	}
	second.release()
	first.release()
	first.release()
	if budget.Used() != 0 {
		t.Fatal("leases not reclaimed", budget.Used())
	}
	healthy := b.readResponse(context.Background(), nil, strings.NewReader("healthy"))
	defer healthy.release()
	if healthy.err != nil {
		t.Fatal("released capacity unavailable", healthy.err)
	}
}

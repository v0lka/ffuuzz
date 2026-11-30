package triage

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

type ownedMLReplayFunc func(context.Context, model.RecordingSession, string, time.Duration, []model.ResponseExtractionRule) ([]model.ExchangeResult, error)

func (f ownedMLReplayFunc) ReplayIsolatedSession(ctx context.Context, s model.RecordingSession, base string, timeout time.Duration, rules []model.ResponseExtractionRule) ([]model.ExchangeResult, error) {
	return f(ctx, s, base, timeout, rules)
}

// Real replay allocations expose leaks that synthetic response slices cannot detect.
func TestMLControlResponseLeaseOwnership(t *testing.T) {
	for _, scenario := range []string{"ready", "unhealthy_first", "unhealthy_later", "wrong_identity", "wrong_timeout", "truncated", "result_error", "replay_error", "length_mismatch", "cancelled_current", "cancelled_between", "byte_limit"} {
		t.Run(scenario, func(t *testing.T) {
			body := "healthy"
			if scenario == "byte_limit" {
				body = strings.Repeat("h", 1<<20)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			defer server.Close()
			rep := replayer.New(server.Client(), zerolog.Nop())
			rep.Responses = replayer.NewResponseBudget(64 << 20)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			control := model.RecordingSession{Entries: []model.Exchange{
				{RequestID: "setup", Request: model.RequestData{Method: "GET", Path: "/setup", Query: "PRIVATE_SETUP"}},
				{RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/target", Query: "PRIVATE_TARGET"}},
			}}
			type lease struct {
				call, index, retainedBytes int
				releases                   atomic.Int32
			}
			var leases []*lease
			calls := 0
			failure := errors.New("replay failed after returning responses")
			wrapped := ownedMLReplayFunc(func(ctx context.Context, s model.RecordingSession, base string, timeout time.Duration, rules []model.ResponseExtractionRule) ([]model.ExchangeResult, error) {
				// Only selected observations may survive into the next prefix replay.
				for _, l := range leases {
					want := int32(0)
					if l.index == 0 {
						want = 1
					}
					if l.releases.Load() != want {
						t.Fatalf("lease survived with wrong owner before replay: %+v", l)
					}
				}
				calls++
				results, err := rep.ReplayIsolatedSession(ctx, s, base, timeout, rules)
				if err != nil || len(results) != 2 {
					t.Fatalf("real replay fixture failed: results=%d, err=%v", len(results), err)
				}
				for i := range results {
					l := &lease{call: calls, index: i, retainedBytes: results[i].RetainedResponseBytes()}
					leases = append(leases, l)
					release := results[i].ReleaseResponse
					if release == nil || l.retainedBytes == 0 || results[i].RequestBeforeReplay == nil {
						t.Fatal("fixture did not reserve memory and retain the private request")
					}
					results[i].ReleaseResponse = func() {
						l.releases.Add(1)
						release()
						if scenario == "cancelled_between" && l.call == 1 && l.index == 0 {
							cancel()
						}
					}
				}
				if scenario == "unhealthy_first" {
					results[0].StatusCode = 500
				}
				if calls == 2 {
					switch scenario {
					case "unhealthy_later":
						results[0].StatusCode = 403
					case "wrong_identity":
						results[1].Exchange.RequestID = "different"
					case "wrong_timeout":
						results[1].TimeoutMs--
					case "truncated":
						results[1].BodyTruncated = true
					case "result_error":
						results[1].Err = failure
					case "replay_error":
						err = failure
					case "length_mismatch":
						results = append(results, model.ExchangeResult{})
					case "cancelled_current":
						cancel()
					}
				}
				return results, err
			})
			n := 3
			if scenario == "byte_limit" {
				n = 32
			}
			out, err := CollectMLControls(ctx, control, 1, server.URL, time.Second, nil, false, wrapped, zerolog.Nop(), n)
			if scenario == "ready" {
				if err != nil || len(out) != n {
					t.Fatalf("healthy controls failed: %d, %v", len(out), err)
				}
				wantBytes := 0
				for _, l := range leases {
					if l.index == 1 {
						wantBytes += l.retainedBytes
					}
				}
				if used := rep.Responses.Used(); used != wantBytes {
					t.Fatalf("prefix leases retained: used=%d selected=%d", used, wantBytes)
				}
				for _, r := range out {
					if !reflect.DeepEqual(r.Exchange, model.Exchange{}) || r.RequestBeforeReplay != nil || string(r.RespBody) != body {
						t.Fatal("controls retained private requests or lost their live response")
					}
				}
			} else if err == nil || out != nil {
				t.Fatalf("failed collection returned partial controls: %d, %v", len(out), err)
			}
			if scenario == "byte_limit" && !errors.Is(err, ErrMLControlBytes) {
				t.Fatalf("wrong byte-limit failure: %v", err)
			}
			model.ReleaseExchangeResults(out)
			model.ReleaseExchangeResults(out)
			if used := rep.Responses.Used(); used != 0 {
				t.Fatalf("response reservation leaked: %d bytes", used)
			}
			for _, l := range leases {
				if got := l.releases.Load(); got != 1 {
					t.Fatalf("response release called %d times: call=%d index=%d", got, l.call, l.index)
				}
			}
		})
	}
}

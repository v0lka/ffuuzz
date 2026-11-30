package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/traffic"
	"github.com/rs/zerolog"
)

type preparedReproductionTransport func(*http.Request) (*http.Response, error)

func (f preparedReproductionTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func preparedReproductionPayload() model.ArtifactPayload {
	control := model.RecordingSession{Entries: []model.Exchange{{RequestID: "saved-request", Request: model.RequestData{Method: "GET", Path: "/PRIVATE_PATH"}}}}
	candidate := control
	candidate.Entries = append([]model.Exchange(nil), control.Entries...)
	candidate.Entries[0].Request.Query = "trigger"
	index := 0
	return model.ArtifactPayload{
		SchemaVersion: 2, FindingID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		CampaignID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", RunID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc",
		Target:  model.TargetURL{BaseURL: "https://prepared.example.test"},
		Session: candidate, ServerErrorControlSession: &control, MatchedExchangeIndex: &index,
		FailureCriterion: model.FailureCriterion{Type: model.FindingServerError, HTTPStatus: 500, TimeoutMs: 1000},
		MutationSeed:     9007199254740993,
	}
}

func newPreparedReproductionEngine(t *testing.T, transport http.RoundTripper) *Engine {
	t.Helper()
	global := traffic.New(1, 1000000)
	// Nil stores, absent artifacts and a reader which must never run prove the
	// prepared entry cannot silently return to manual source loading.
	e := NewEngine(nil, nil, nil, nil, "/PRIVATE_ABSENT_ARTIFACTS", zerolog.Nop(),
		WithReplayClient(&http.Client{Transport: transport}), WithTrafficController(global))
	e.artifactReader = func(context.Context, string, int64, string) ([]byte, error) {
		t.Error("prepared reproduction reopened an artifact")
		return nil, errors.New("PRIVATE_UNEXPECTED_READ")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := e.StopAll(ctx); err != nil {
			t.Error("prepared engine did not drain", err)
		}
		if err := global.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return e
}

func preparedReproductionGuard(t *testing.T) *traffic.HTTPGuard {
	t.Helper()
	lane := traffic.New(1, 1000000)
	t.Cleanup(func() { _ = lane.Close(context.Background()) })
	return &traffic.HTTPGuard{
		Context: context.Background(), Lane: lane,
		Check:         func(context.Context, *http.Request) error { return nil },
		Admit:         func(context.Context, *http.Request) (func(), error) { return func() {}, nil },
		CheckRedirect: func(*http.Request, []*http.Request) error { return nil },
	}
}

func preparedReproductionResponse(r *http.Request, code int) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Request: r, Body: io.NopCloser(strings.NewReader("PRIVATE_RESPONSE"))}
}

func TestRunPreparedReproductionUsesExistingCriterionWithoutSourceReads(t *testing.T) {
	var sends, checks, admits, settlements atomic.Int64
	e := newPreparedReproductionEngine(t, preparedReproductionTransport(func(r *http.Request) (*http.Response, error) {
		sends.Add(1)
		code := http.StatusOK
		if r.URL.RawQuery == "trigger" {
			code = http.StatusInternalServerError
		}
		return preparedReproductionResponse(r, code), nil
	}))
	guard := preparedReproductionGuard(t)
	guard.Check = func(context.Context, *http.Request) error { checks.Add(1); return nil }
	guard.Admit = func(context.Context, *http.Request) (func(), error) {
		admits.Add(1)
		return func() { settlements.Add(1) }, nil
	}
	payload := preparedReproductionPayload()
	before, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	result, err := e.RunPreparedReproduction(traffic.WithHTTPGuard(context.Background(), guard), payload, 3)
	if err != nil || result.Verdict != "confirmed" || result.Runs != 3 || result.CompletedRuns != 3 || result.MatchedRuns != 3 || result.HealthyControls != 6 || len(result.Samples) != 9 {
		t.Fatal("prepared input did not use existing controlled comparison", result, err)
	}
	if sends.Load() != 9 || checks.Load() != 9 || admits.Load() != 9 || settlements.Load() != 9 {
		t.Fatal("controlled requests bypassed admission or did not settle", sends.Load(), checks.Load(), admits.Load(), settlements.Load())
	}
	after, err := json.Marshal(payload)
	if err != nil || string(before) != string(after) {
		t.Fatal("prepared evaluator changed caller-owned input", err)
	}
	encoded, err := json.Marshal(result)
	if err != nil || strings.Contains(string(encoded), "PRIVATE") || strings.Contains(string(encoded), "body_b64") {
		t.Fatal("result retained private replay content", err)
	}
	e.mu.Lock()
	active := len(e.preparedReproductions)
	e.mu.Unlock()
	if active != 0 {
		t.Fatal("completed replay retained its engine lifetime")
	}
}

func TestRunPreparedReproductionRejectsIncompleteAdmissionBeforeTransport(t *testing.T) {
	for _, scenario := range []string{"absent_guard", "empty_guard", "context", "lane", "check", "admit", "redirect", "network", "schema", "finding", "campaign", "run", "type", "cancelled_guard", "cancelled_observer", "zero_runs", "one_run", "two_runs", "many_runs", "closed"} {
		t.Run(scenario, func(t *testing.T) {
			var sends atomic.Int64
			e := newPreparedReproductionEngine(t, preparedReproductionTransport(func(r *http.Request) (*http.Response, error) {
				sends.Add(1)
				return preparedReproductionResponse(r, http.StatusOK), nil
			}))
			guard, payload, runs := preparedReproductionGuard(t), preparedReproductionPayload(), 3
			ctx := context.Background()
			switch scenario {
			case "absent_guard":
				guard = nil
			case "empty_guard":
				guard = &traffic.HTTPGuard{}
			case "context":
				guard.Context = nil
			case "lane":
				guard.Lane = nil
			case "check":
				guard.Check = nil
			case "admit":
				guard.Admit = nil
			case "redirect":
				guard.CheckRedirect = nil
			case "network":
				e.network = nil
			case "schema":
				payload.SchemaVersion = 1
			case "finding":
				payload.FindingID = "PRIVATE_INVALID_ID"
			case "campaign":
				payload.CampaignID = strings.ToUpper(payload.CampaignID)
			case "run":
				payload.RunID = ""
			case "type":
				payload.FailureCriterion.Type = ""
			case "cancelled_guard":
				root, cancel := context.WithCancel(context.Background())
				cancel()
				guard.Context = root
			case "cancelled_observer":
				observer, cancel := context.WithCancel(context.Background())
				cancel()
				ctx = observer
			case "zero_runs":
				runs = 0
			case "one_run":
				runs = 1
			case "two_runs":
				runs = 2
			case "many_runs":
				runs = 21
			case "closed":
				if err := e.StopAll(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			if guard != nil {
				ctx = traffic.WithHTTPGuard(ctx, guard)
			}
			result, err := e.RunPreparedReproduction(ctx, payload, runs)
			if err == nil || result.Verdict == "confirmed" || result.Verdict == "not_reproduced" || sends.Load() != 0 {
				t.Fatal("invalid entry reached transport or became an observation", result, err, sends.Load())
			}
			if strings.Contains(err.Error(), "PRIVATE") {
				t.Fatal("entry error exposed source details")
			}
			if scenario == "one_run" || scenario == "two_runs" {
				if !errors.Is(err, errPreparedReproductionRuns) {
					t.Fatal("unsupported count was not explicit", err)
				}
			}
		})
	}
}

func TestRunPreparedReproductionPreservesGuardDenialAsFailure(t *testing.T) {
	for _, stage := range []string{"check", "admit", "check_cancel", "admit_cancel"} {
		t.Run(stage, func(t *testing.T) {
			denied := errors.New("fixture permission denied")
			var sends atomic.Int64
			e := newPreparedReproductionEngine(t, preparedReproductionTransport(func(r *http.Request) (*http.Response, error) {
				sends.Add(1)
				return preparedReproductionResponse(r, http.StatusOK), nil
			}))
			guard := preparedReproductionGuard(t)
			root, cancel := context.WithCancel(context.Background())
			defer cancel()
			guard.Context = root
			deny := func() error {
				if strings.HasSuffix(stage, "_cancel") {
					cancel()
				}
				return denied
			}
			if strings.HasPrefix(stage, "check") {
				guard.Check = func(context.Context, *http.Request) error { return deny() }
			} else {
				guard.Admit = func(context.Context, *http.Request) (func(), error) { return nil, deny() }
			}
			result, err := e.RunPreparedReproduction(traffic.WithHTTPGuard(context.Background(), guard), preparedReproductionPayload(), 3)
			var guarded *traffic.HTTPGuardError
			if !errors.Is(err, denied) || !errors.As(err, &guarded) || result.Verdict != "incomplete" || result.CompletedRuns != 0 || sends.Load() != 0 {
				t.Fatal("guard denial became a target outcome", result, err, sends.Load())
			}
		})
	}
}

func TestRunPreparedReproductionRejectsUnsupportedCriterionWithoutTraffic(t *testing.T) {
	for _, scenario := range []string{"unsupported_type", "missing_control", "paused_ml"} {
		t.Run(scenario, func(t *testing.T) {
			var sends atomic.Int64
			e := newPreparedReproductionEngine(t, preparedReproductionTransport(func(r *http.Request) (*http.Response, error) {
				sends.Add(1)
				return preparedReproductionResponse(r, http.StatusOK), nil
			}))
			payload := preparedReproductionPayload()
			switch scenario {
			case "unsupported_type":
				payload.FailureCriterion.Type = "PRIVATE_UNSUPPORTED"
			case "missing_control":
				payload.ServerErrorControlSession = nil
			case "paused_ml":
				payload.FailureCriterion.Type = model.FindingEmbedding
				e.mlPaused = true
			}
			result, err := e.RunPreparedReproduction(traffic.WithHTTPGuard(context.Background(), preparedReproductionGuard(t)), payload, 3)
			if !errors.Is(err, errPreparedReproductionFailed) || result.Verdict != "incomplete" || sends.Load() != 0 || strings.Contains(err.Error(), "PRIVATE") {
				t.Fatal("unsupported criterion did not fail locally", result, err, sends.Load())
			}
		})
	}
}

func TestRunPreparedReproductionJoinsGlobalAndTaskSlots(t *testing.T) {
	for _, occupied := range []string{"global", "task"} {
		t.Run(occupied, func(t *testing.T) {
			var sends, admits atomic.Int64
			e := newPreparedReproductionEngine(t, preparedReproductionTransport(func(r *http.Request) (*http.Response, error) {
				sends.Add(1)
				code := http.StatusOK
				if r.URL.RawQuery == "trigger" {
					code = http.StatusInternalServerError
				}
				return preparedReproductionResponse(r, code), nil
			}))
			guard := preparedReproductionGuard(t)
			checked := make(chan struct{})
			checkedOnce := sync.OnceFunc(func() { close(checked) })
			guard.Check = func(context.Context, *http.Request) error { checkedOnce(); return nil }
			guard.Admit = func(context.Context, *http.Request) (func(), error) { admits.Add(1); return func() {}, nil }
			controller := e.network
			if occupied == "task" {
				controller = guard.Lane
			}
			release, err := controller.Acquire(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			release = sync.OnceFunc(release)
			defer release()
			done := make(chan error, 1)
			go func() {
				_, err := e.RunPreparedReproduction(traffic.WithHTTPGuard(context.Background(), guard), preparedReproductionPayload(), 3)
				done <- err
			}()
			select {
			case <-checked:
			case <-time.After(2 * time.Second):
				t.Fatal("prepared replay did not reach joint admission")
			}
			if sends.Load() != 0 || admits.Load() != 0 {
				t.Fatal("prepared replay bypassed an occupied slot")
			}
			release()
			select {
			case err := <-done:
				if err != nil || sends.Load() != 9 || admits.Load() != 9 {
					t.Fatal("prepared replay did not resume through joint admission", err, sends.Load(), admits.Load())
				}
			case <-time.After(2 * time.Second):
				t.Fatal("prepared replay did not finish after releasing the slot")
			}
		})
	}
}

type preparedReproductionBlockingBody struct {
	ctx                                   context.Context
	started, cancelled, allowExit, closed chan struct{}
}

func (b *preparedReproductionBlockingBody) Read([]byte) (int, error) {
	close(b.started)
	<-b.ctx.Done()
	close(b.cancelled)
	<-b.allowExit
	return 0, b.ctx.Err()
}

func (b *preparedReproductionBlockingBody) Close() error { close(b.closed); return nil }

func TestRunPreparedReproductionShutdownCancelsAndDrainsBodyWork(t *testing.T) {
	body := &preparedReproductionBlockingBody{started: make(chan struct{}), cancelled: make(chan struct{}), allowExit: make(chan struct{}), closed: make(chan struct{})}
	allowExit := sync.OnceFunc(func() { close(body.allowExit) })
	defer allowExit()
	e := newPreparedReproductionEngine(t, preparedReproductionTransport(func(r *http.Request) (*http.Response, error) {
		body.ctx = r.Context()
		response := preparedReproductionResponse(r, http.StatusOK)
		response.Body = body
		return response, nil
	}))
	guard := preparedReproductionGuard(t)
	done := make(chan error, 1)
	go func() {
		_, err := e.RunPreparedReproduction(traffic.WithHTTPGuard(context.Background(), guard), preparedReproductionPayload(), 3)
		done <- err
	}()
	select {
	case <-body.started:
	case <-time.After(2 * time.Second):
		t.Fatal("prepared replay never entered response body work")
	}
	shutdown := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		shutdown <- e.StopAll(ctx)
	}()
	select {
	case <-body.cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("engine shutdown did not cancel prepared work")
	}
	select {
	case err := <-shutdown:
		t.Fatal("shutdown returned before response body work exited", err)
	default:
	}
	allowExit()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("shutdown lost cancellation", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled replay did not finish")
	}
	select {
	case err := <-shutdown:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not drain prepared reproduction")
	}
	select {
	case <-body.closed:
	default:
		t.Fatal("shutdown did not close the response body")
	}
}

func TestRunPreparedReproductionConcurrentCallsKeepIndependentResults(t *testing.T) {
	var sends atomic.Int64
	e := newPreparedReproductionEngine(t, preparedReproductionTransport(func(r *http.Request) (*http.Response, error) {
		sends.Add(1)
		code := http.StatusOK
		if r.URL.RawQuery == "trigger" {
			code = http.StatusInternalServerError
		}
		return preparedReproductionResponse(r, code), nil
	}))
	first, second := preparedReproductionPayload(), preparedReproductionPayload()
	second.FindingID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	second.Session.Entries[0].Request.Query = "healthy"
	type outcome struct {
		result model.ReproductionResult
		err    error
	}
	results := [2]chan outcome{make(chan outcome, 1), make(chan outcome, 1)}
	for i, payload := range []model.ArtifactPayload{first, second} {
		guard := preparedReproductionGuard(t)
		go func() {
			result, err := e.RunPreparedReproduction(traffic.WithHTTPGuard(context.Background(), guard), payload, 3)
			results[i] <- outcome{result, err}
		}()
	}
	for i, want := range []string{"confirmed", "not_reproduced"} {
		select {
		case got := <-results[i]:
			if got.err != nil || got.result.Verdict != want || got.result.Runs != 3 || got.result.CompletedRuns != 3 {
				t.Fatal("concurrent prepared calls shared evaluator state", i, got.result, got.err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("concurrent prepared call did not finish")
		}
	}
	if sends.Load() != 18 {
		t.Fatal("concurrent calls did not retain their own comparison runs", sends.Load())
	}
}

package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/mitm"
	"ffuuzz/internal/model"
	"ffuuzz/internal/recorder"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/traffic"
	"github.com/rs/zerolog"
)

type resourceCampaignStore struct {
	mockCampaignStore
	mu    sync.Mutex
	items map[string]model.Campaign
}

func (s *resourceCampaignStore) GetByID(_ context.Context, id string) (*model.Campaign, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.items[id]
	if !ok {
		return nil, nil
	}
	return &c, nil
}
func (s *resourceCampaignStore) UpdateStatus(_ context.Context, id string, old, next model.CampaignStatus) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.items[id]
	if c.Status != old {
		return false, nil
	}
	c.Status = next
	s.items[id] = c
	return true, nil
}

type resourceRecordings struct{}

func (resourceRecordings) GetByID(_ context.Context, id string, _ bool, _ int) (*model.RecordingSession, error) {
	return &model.RecordingSession{ID: id, Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/" + id}, Response: model.ResponseData{Status: 200}}}}, nil
}

type discardTrafficRecorder struct{}

func (discardTrafficRecorder) Record(*recorder.TxRecord) error { return nil }
func (discardTrafficRecorder) Close() error                    { return nil }

func TestRealCampaignsAndReproductionShareProcessPacer(t *testing.T) {
	var mu sync.Mutex
	var starts []time.Time
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		starts = append(starts, time.Now())
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()
	store := &resourceCampaignStore{items: make(map[string]model.Campaign)}
	for i := range 3 {
		id := fmt.Sprint(i)
		store.items[id] = model.Campaign{ID: id, Status: model.CampaignCreated, RecordingIDs: []string{id}, Config: model.CampaignConfig{Target: model.TargetURL{BaseURL: target.URL}, Limits: model.CampaignLimits{Workers: 1, RPS: 1000, MaxTests: 4, ReqTimeoutMs: 50}}}
	}
	mgr := corpus.NewManager(resourceRecordings{}, zerolog.Nop())
	e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, mgr, t.TempDir(), zerolog.Nop(), WithRuntimeLimits(model.RuntimeLimits{MaxCampaigns: 2, MaxWorkers: 2, RPS: 10}))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	defer func() {
		if err := e.StopAll(ctx); err != nil {
			t.Error(err)
		}
	}()
	for i := range 2 {
		c, _ := store.GetByID(ctx, fmt.Sprint(i))
		if err := e.StartCampaign(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	third, _ := store.GetByID(ctx, "2")
	if err := e.StartCampaign(ctx, third); !errors.Is(err, model.ErrResourceLimit) {
		t.Fatalf("third campaign start: %v", err)
	}
	third, _ = store.GetByID(ctx, "2")
	if third.Status != model.CampaignCreated {
		t.Fatal("admission rejection changed state")
	}
	policy, release, err := e.traffic.forReproduce(ctx, "0")
	if err != nil {
		t.Fatal(err)
	}
	rep := replayer.New(nil, zerolog.Nop())
	rep.Traffic = policy
	// Queuing for global RPS takes longer than the active 50 ms HTTP budget.
	result := rep.ReplayExchange(ctx, model.Exchange{Request: model.RequestData{Method: "GET", Path: "/reproduce"}}, target.URL, replayer.NewWorkerContext(50*time.Millisecond, zerolog.Nop()))
	checkTrafficRelease(t, release)
	if result.Err != nil || result.StatusCode != http.StatusNoContent {
		t.Fatalf("reproduction: %+v", result)
	}
	// The ordinary and crawl proxies share this exact forwarding admission hook.
	for _, crawl := range []bool{false, true} {
		cfg := mitm.Config{AcquireForward: e.AcquireExternalTraffic, Recorder: discardTrafficRecorder{}, MaxBodyBytes: 1024, ForwardTimeout: 50 * time.Millisecond, Logger: zerolog.Nop()}
		if crawl {
			cfg.BeforeForward = func(context.Context, *http.Request) error { return nil }
		}
		p := mitm.New(cfg)
		server := httptest.NewServer(p)
		proxyURL, _ := url.Parse(server.URL)
		transport := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
		client := &http.Client{Transport: transport, Timeout: 2 * time.Second}
		resp, err := client.Get(target.URL + "/proxy")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		transport.CloseIdleConnections()
		if err := p.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		server.Close()
	}
	for e.IsRunning("0") || e.IsRunning("1") {
		select {
		case <-ctx.Done():
			t.Fatal("campaigns did not finish")
		case <-time.After(time.Millisecond):
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(starts) != 11 {
		t.Fatalf("requests=%d want 11", len(starts))
	}
	if starts[len(starts)-1].Sub(starts[0]) < 950*time.Millisecond {
		t.Fatal("combined RPS exceeded")
	}
	for _, id := range []string{"0", "1"} {
		c, _ := store.GetByID(ctx, id)
		if c.Status != model.CampaignFinished {
			t.Fatalf("campaign %s: %s", id, c.Status)
		}
	}
}

func TestRequestSlotsHoldThroughBodyAndReleaseOnFailure(t *testing.T) {
	r := traffic.New(1, 100)
	defer func() { _ = r.Close(context.Background()) }()
	bodyStarted := make(chan struct{})
	unblock := make(chan struct{})
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(bodyStarted)
		<-unblock
	}))
	defer target.Close()
	rep := replayer.New(nil, zerolog.Nop())
	rep.Traffic = &replayer.TrafficPolicy{Acquire: r.Enter}
	done := make(chan replayer.ExchangeResult, 1)
	go func() {
		done <- rep.ReplayExchange(context.Background(), model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}}, target.URL, nil)
	}()
	<-bodyStarted
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if release, err := r.Enter(ctx); err == nil {
		release()
		t.Fatal("body read released request slot early")
	}
	close(unblock)
	if result := <-done; result.Err != nil {
		t.Fatal(result.Err)
	}
	for _, ex := range []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/"}}, {Request: model.RequestData{Method: "GET", Path: "/", HTTP1Framing: "conflicting_content_length"}}} {
		result := rep.ReplayExchange(context.Background(), ex, "http://127.0.0.1:0", nil)
		if result.Err == nil {
			t.Fatal("expected connection failure")
		}
		check, checkCancel := context.WithTimeout(context.Background(), time.Second)
		release, err := r.Enter(check)
		checkCancel()
		if err != nil {
			t.Fatalf("failed replay leaked slot: %v", err)
		}
		release()
	}
}

// The production HTTP registry must join local pacing with the shared protocol budget.
func TestHTTPPacingDoesNotStarveExternalTraffic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := traffic.New(1, 1000)
		defer func() { _ = network.Close(context.Background()) }()
		e := NewEngine(&mockCampaignStore{}, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop(), WithTrafficController(network))
		item, finish := e.traffic.forCampaign("slow", 1)
		defer func() { _ = finish() }()
		rep := replayer.New(&http.Client{Transport: adaptiveTransport(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("ok"))}, nil
		})}, zerolog.Nop())
		rep.Traffic = item.policy
		exchange := model.Exchange{Request: model.RequestData{Method: "GET", Path: "/"}}
		if result := rep.ReplayExchange(context.Background(), exchange, "http://target.invalid", nil); result.Err != nil {
			t.Fatal(result.Err)
		}
		done := make(chan replayer.ExchangeResult, 1)
		go func() { done <- rep.ReplayExchange(context.Background(), exchange, "http://target.invalid", nil) }()
		synctest.Wait()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		release, err := e.AcquireExternalTraffic(ctx)
		if err != nil {
			t.Fatal("HTTP rate wait blocked another protocol", err)
		}
		release()
		if result := <-done; result.Err != nil {
			t.Fatal(result.Err)
		}
	})
}

package api

import (
	"context"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

type mockCrawlManager struct {
	start func(model.CrawlConfig) (*model.CrawlJob, error)
	job   *model.CrawlJob
	stops int
}

func (*mockCrawlManager) Activity() []model.TrafficActivity { return nil }
func (m *mockCrawlManager) Start(_ context.Context, c model.CrawlConfig) (*model.CrawlJob, error) {
	return m.start(c)
}
func (m *mockCrawlManager) Get(context.Context, string) (*model.CrawlJob, error) { return m.job, nil }
func (m *mockCrawlManager) Stop(context.Context, string) (*model.CrawlJob, error) {
	m.stops++
	return m.job, nil
}

func TestCrawlAPIValidatesBeforeStartingAndExposesLifecycle(t *testing.T) {
	id := "11111111-1111-1111-1111-111111111111"
	starts := 0
	m := &mockCrawlManager{job: &model.CrawlJob{ID: id, Status: model.CrawlRunning}, start: func(c model.CrawlConfig) (*model.CrawlJob, error) {
		starts++
		if c.RPS == 0 || c.MaxRequests == 0 || c.MaxDepth == nil {
			t.Fatal("missing normalized limits")
		}
		return &model.CrawlJob{ID: id, Status: model.CrawlQueued}, nil
	}}
	s := newTestServer(t, func(cfg *testServerConfig) { cfg.Crawler = m })
	for i, tc := range []struct {
		body string
		code int
	}{{`{"target_url":"https://example.test"}`, 202}, {`{"target_url":"file:///etc/passwd"}`, 400}, {`{"target_url":"https://example.test","max_requests":-1}`, 400}, {`{"target_url":"https://example.test","unknown":1}`, 400}, {`{"target_url":"https://example.test"} {}`, 400}} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/v1/crawl", strings.NewReader(tc.body))
		req.Header.Set("Idempotency-Key", t.Name()+strconv.Itoa(i))
		s.router.ServeHTTP(w, req)
		if w.Code == 202 {
			if done := pollCampaignReceipt(t, s, decodeCampaignReceipt(t, w).ID); done.Status != "COMPLETED" {
				t.Fatal(done)
			}
		}
		if w.Code != tc.code {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	if starts != 1 {
		t.Fatalf("invalid requests started work: %d", starts)
	}
	for _, tc := range []struct{ method, path string }{{"GET", "/api/v1/crawl/" + id + "/status"}, {"POST", "/api/v1/crawl/" + id + "/stop"}} {
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	if m.stops != 1 {
		t.Fatal("stop not routed")
	}
}

func TestCrawlAPIUnavailableAndNotFound(t *testing.T) {
	s := newTestServer(t)
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/v1/crawl", strings.NewReader(`{"target_url":"https://example.test"}`))
	req.Header.Set("Idempotency-Key", t.Name())
	s.router.ServeHTTP(w, req)
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
	s = newTestServer(t, func(cfg *testServerConfig) { cfg.Crawler = &mockCrawlManager{} })
	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/crawl/11111111-1111-1111-1111-111111111111/status", nil))
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
}

// The public API accepts explicit browser setup without returning its credentials.
func TestCrawlAPIBrowserSetupContract(t *testing.T) {
	starts := 0
	m := &mockCrawlManager{start: func(c model.CrawlConfig) (*model.CrawlJob, error) {
		starts++
		if c.BrowserStepTimeoutMS != 1500 || c.BrowserReadySelector != "#ready" || len(c.BrowserSteps) != 2 || c.BrowserSteps[1].Value != "private" {
			t.Fatal("browser setup lost at API boundary")
		}
		return &model.CrawlJob{ID: "11111111-1111-1111-1111-111111111111", Status: model.CrawlQueued}, nil
	}}
	s := newTestServer(t, func(c *testServerConfig) { c.Crawler = m })
	for i, tc := range []struct {
		body string
		code int
	}{
		{`{"target_url":"https://example.test/","mode":"browser","browser_ready_selector":"#ready","browser_step_timeout_ms":1500,"browser_steps":[{"action":"navigate","url":"https://example.test/login"},{"action":"fill","selector":"#password","value":"private"}]}`, 202},
		{`{"target_url":"https://example.test/","mode":"http","browser_steps":[{"action":"navigate","url":"https://example.test/login"}]}`, 400},
		{`{"target_url":"https://example.test/","mode":"browser","browser_steps":[{"action":"navigate","url":"file:///private"}]}`, 400},
		{`{"target_url":"https://example.test/","mode":"browser","browser_steps":[{"action":"navigate","url":"https://example.test/","script":"private"}]}`, 400},
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/v1/crawl", strings.NewReader(tc.body))
		req.Header.Set("Idempotency-Key", t.Name()+strconv.Itoa(i))
		s.router.ServeHTTP(w, req)
		if w.Code == 202 {
			if done := pollCampaignReceipt(t, s, decodeCampaignReceipt(t, w).ID); done.Status != "COMPLETED" {
				t.Fatal(done)
			}
		}
		if w.Code != tc.code || strings.Contains(w.Body.String(), "private") {
			t.Fatalf("invalid browser API response: %d", w.Code)
		}
	}
	if starts != 1 {
		t.Fatal("invalid setup started work")
	}
}

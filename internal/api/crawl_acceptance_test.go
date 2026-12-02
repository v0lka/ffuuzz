package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

// Losing or cancelling an observer must not create another discovery job.
func TestCrawlAcceptanceRetriesUseOneDurableOperation(t *testing.T) {
	var starts atomic.Int32
	entered, unblock := make(chan struct{}), make(chan struct{})
	id := "11111111-1111-4111-8111-111111111111"
	manager := &mockCrawlManager{start: func(c model.CrawlConfig) (*model.CrawlJob, error) {
		starts.Add(1)
		close(entered)
		<-unblock
		if c.RPS <= 0 {
			t.Error("configuration was not normalized")
		}
		return &model.CrawlJob{ID: id, Status: model.CrawlQueued}, nil
	}}
	s := newTestServer(t, func(c *testServerConfig) { c.Crawler = manager })
	defer func() {
		select {
		case <-unblock:
		default:
			close(unblock)
		}
	}()
	request := func(ctx context.Context, key, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, "POST", "/api/v1/crawl", strings.NewReader(body))
		req.Header.Set("Idempotency-Key", key)
		response := httptest.NewRecorder()
		s.router.ServeHTTP(response, req)
		return response
	}
	ctx, cancel := context.WithCancel(context.Background())
	first := decodeCampaignReceipt(t, request(ctx, "crawl-retry-request", `{"target_url":"https://example.test/"}`))
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("crawl did not start")
	}
	cancel()
	again := decodeCampaignReceipt(t, request(context.Background(), "crawl-retry-request", `{"target_url":"https://example.test/"}`))
	if first.ID != again.ID || first.Kind != "start_crawl" {
		t.Fatal(first, again)
	}
	conflict := request(context.Background(), "crawl-retry-request", `{"target_url":"https://other.test/"}`)
	if conflict.Code != 409 {
		t.Fatal(conflict.Code, conflict.Body.String())
	}
	missing := request(context.Background(), "", `{"target_url":"https://example.test/"}`)
	if missing.Code != 400 {
		t.Fatal(missing.Code, missing.Body.String())
	}
	close(unblock)
	done := pollCampaignReceipt(t, s, first.ID)
	if done.Status != "COMPLETED" || done.ResourceID != id || starts.Load() != 1 {
		t.Fatal(done, starts.Load())
	}
}

// Existing receipts remain readable even when a later startup disables discovery.
func TestCrawlRetryReadsReceiptBeforeCheckingAvailability(t *testing.T) {
	ledger := operations.NewMemoryLedger()
	calls := 0
	enabled := operations.NewEphemeral(operations.Config{Ledger: ledger, Crawler: &mockCrawlManager{start: func(model.CrawlConfig) (*model.CrawlJob, error) {
		calls++
		return &model.CrawlJob{ID: "11111111-1111-4111-8111-111111111111"}, nil
	}}})
	firstServer := newTestServer(t, func(c *testServerConfig) { c.Operations = enabled })
	call := func(server *Server) *httptest.ResponseRecorder {
		request := httptest.NewRequest("POST", "/api/v1/crawl", strings.NewReader(`{"target_url":"https://example.test/"}`))
		request.Header.Set("Idempotency-Key", "retained-crawl-request")
		response := httptest.NewRecorder()
		server.router.ServeHTTP(response, request)
		return response
	}
	receipt := decodeCampaignReceipt(t, call(firstServer))
	if done := pollCampaignReceipt(t, firstServer, receipt.ID); done.Status != "COMPLETED" {
		t.Fatal(done)
	}
	if err := enabled.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	disabled := operations.NewEphemeral(operations.Config{Ledger: ledger})
	defer func() {
		if err := disabled.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	laterServer := newTestServer(t, func(c *testServerConfig) { c.Operations = disabled })
	retry := decodeCampaignReceipt(t, call(laterServer))
	if retry.ID != receipt.ID || retry.Status != "COMPLETED" || calls != 1 {
		t.Fatal(retry, calls)
	}
}

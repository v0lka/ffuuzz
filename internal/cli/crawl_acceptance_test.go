package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// Real discovery must survive a lost receipt and finish after its observer disconnects.
func TestLiveBuiltProductCrawlAcceptance(t *testing.T) {
	dsn, binary := os.Getenv("FFUUZZ_PRODUCT_TEST_DSN"), os.Getenv("FFUUZZ_SMOKE_BINARY")
	if dsn == "" || binary == "" {
		if os.Getenv("FFUUZZ_REQUIRE_PRODUCT_TESTS") == "1" {
			t.Fatal("product acceptance configuration required")
		}
		t.Skip("dedicated PostgreSQL and built binary required")
	}
	if err := validateProductTestDSN(dsn); err != nil || !filepath.IsAbs(binary) {
		t.Fatal("dedicated local database and absolute binary required", err)
	}
	database := productDatabase(t, dsn)
	var hits atomic.Int32
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><body>acceptance</body></html>"))
	}))
	defer target.Close()
	defer unblock()
	var receipt operations.Operation
	var job model.CrawlJob
	t.Cleanup(func() {
		if _, err := database.Exec(`DELETE FROM operation_requests WHERE id=$1`, receipt.ID); err != nil && receipt.ID != "" {
			t.Error(err)
		}
		if _, err := database.Exec(`DELETE FROM crawl_jobs WHERE id=$1`, job.ID); err != nil && job.ID != "" {
			t.Error(err)
		}
		if _, err := database.Exec(`DELETE FROM recordings WHERE id=ANY($1::uuid[])`, pq.Array(job.RecordingIDs)); err != nil {
			t.Error(err)
		}
	})
	p := startProduct(t, binary, dsn, t.TempDir())
	key := uuid.NewString()
	depth := 0
	robots := false
	input := model.CrawlConfig{TargetURL: target.URL, MaxDepth: &depth, MaxRequests: 4, RPS: 100, DurationSec: 20, RespectRobots: &robots}
	// Drop only the acknowledgement; the accepted server-side job is not repeated.
	transport := p.client.Transport
	p.client.Transport = lostCreationResponseTransport{base: transport}
	if _, err := p.request(context.Background(), http.MethodPost, "/api/v1/crawl", input, key); err == nil {
		t.Fatal("loss fixture unexpectedly received a receipt")
	}
	p.client.Transport = transport
	ctx, cancel := context.WithCancel(context.Background())
	response, err := p.request(ctx, http.MethodPost, "/api/v1/crawl", input, key)
	if err != nil || response.status != http.StatusAccepted || json.Unmarshal(response.body, &receipt) != nil || receipt.ID == "" || receipt.Kind != "start_crawl" {
		t.Fatal("crawl acceptance failed", response.status, err, string(response.body))
	}
	cancel()
	if response.header.Get("Location") != "/api/v1/operations/"+receipt.ID {
		t.Fatal("missing operation location")
	}
	done := productOperation(t, p, receipt.ID)
	if done.Status != "COMPLETED" || done.ResourceID == "" {
		t.Fatal(done)
	}
	job.ID = done.ResourceID
	productEventually(t, func() bool {
		p.mustRequest(t, http.MethodGet, "/api/v1/crawl/"+job.ID+"/status", nil, http.StatusOK, &job)
		return job.Status == model.CrawlRunning && hits.Load() == 1
	})
	unblock()
	productEventually(t, func() bool {
		p.mustRequest(t, http.MethodGet, "/api/v1/crawl/"+job.ID+"/status", nil, http.StatusOK, &job)
		return job.Status == model.CrawlFinished || job.Status == model.CrawlFailed
	})
	if job.Status != model.CrawlFinished || len(job.RecordingIDs) != 1 || hits.Load() != 1 {
		t.Fatal("accepted crawl lost or repeated work", job, hits.Load())
	}
	again, err := p.request(context.Background(), http.MethodPost, "/api/v1/crawl", input, key)
	var duplicate operations.Operation
	if err != nil || again.status != http.StatusAccepted || json.Unmarshal(again.body, &duplicate) != nil || duplicate.ID != receipt.ID || duplicate.ResourceID != job.ID || hits.Load() != 1 {
		t.Fatal("completed retry started another crawl", duplicate, err)
	}
}

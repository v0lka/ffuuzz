package crawler

import (
	"context"
	"ffuuzz/internal/model"
	"fmt"
	"github.com/rs/zerolog"
	"io"
	"net/http"
	"strings"
	"testing"
)

type pageTransport struct{ body string }

func (p pageTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader(p.body))}, nil
}

// A large page produces one progress write, rather than one write per link.
func TestPageDiscoveryBatchesProgressAndStopsCancelledPersistence(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	writes := 0
	jobs := &lifecycleJobs{rows: map[string]model.CrawlJob{}, update: func(ctx context.Context, _ model.CrawlJob) error { writes++; return ctx.Err() }}
	var body strings.Builder
	for i := 0; i < 1000; i++ {
		fmt.Fprintf(&body, `<a href="https://outside.test/%d">x</a>`, i)
	}
	cfg, err := Normalize(model.CrawlConfig{TargetURL: "https://example.test/"})
	if err != nil {
		t.Fatal(err)
	}
	r := &run{ctx: ctx, cancel: cancel, cfg: cfg, svc: &Service{jobs: jobs, logger: zerolog.Nop()}, client: &http.Client{Transport: pageTransport{body.String()}}}
	if err := r.crawlHTTP(); err != nil {
		t.Fatal(err)
	}
	if writes != 1 || r.job.Stats.Skipped != 1000 || r.job.Stats.Visited != 1 {
		t.Fatal(writes, r.job.Stats)
	}
	cancel()
	if err := r.persistProgress(); err != context.Canceled || writes != 1 {
		t.Fatal("cancelled progress reached SQL", err, writes)
	}
}

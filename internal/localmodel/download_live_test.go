package localmodel

import (
	"context"
	"net/http"
	"os"
	"testing"
	"time"
)

// HEAD only: check the pinned distribution URLs without downloading gigabytes.
func TestReviewedDownloadURLs(t *testing.T) {
	if os.Getenv("FFUUZZ_LIVE_ASSET_URL_TEST") != "1" {
		t.Skip("explicit remote URL check required")
	}
	assets := []Artifact{Catalog()[0].Artifact}
	if a, ok := runtimeArtifact(); ok {
		assets = append(assets, a)
	}
	for _, a := range assets {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, a.URL, nil)
		if err != nil {
			cancel()
			t.Fatal("invalid compiled catalog URL")
		}
		client := &http.Client{Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if r.URL.Scheme != "https" || len(via) > 8 {
				return ErrIntegrity
			}
			return nil
		}}
		r, err := client.Do(req)
		if err != nil {
			cancel()
			t.Fatalf("catalog asset HEAD failed: %T", err)
		}
		_ = r.Body.Close()
		cancel()
		if r.StatusCode != 200 {
			t.Fatalf("catalog asset unavailable: status=%d", r.StatusCode)
		}
		t.Logf("reviewed artifact reachable: expected_bytes=%d status=%d", a.Bytes, r.StatusCode)
	}
}

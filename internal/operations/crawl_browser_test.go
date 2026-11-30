package operations

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/crawler"
	"ffuuzz/internal/model"
)

type unavailableBrowserCrawler struct{ Crawler }

func (unavailableBrowserCrawler) Start(context.Context, model.CrawlConfig) (*model.CrawlJob, error) {
	return nil, fmt.Errorf("%w: PRIVATE_INSTALLATION_DETAIL", crawler.ErrBrowserUnavailable)
}

func TestCrawlBrowserFailureHasAnActionableSafeReceipt(t *testing.T) {
	s := NewEphemeral(Config{Crawler: unavailableBrowserCrawler{}})
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	receipt, err := s.SubmitCrawlStart(context.Background(), CrawlAction{
		RequestKey: "unavailable-browser",
		Config:     model.CrawlConfig{TargetURL: "https://example.test/", Mode: "browser"},
	})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		current, err := s.Operation(context.Background(), receipt.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Status == "FAILED" {
			encoded, err := json.Marshal(current)
			if err != nil || current.ErrorCode != "CRAWL_BROWSER_UNAVAILABLE" || strings.Contains(string(encoded), "PRIVATE_INSTALLATION_DETAIL") {
				t.Fatal("browser failure was hidden or disclosed private details", current)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("browser failure did not settle its receipt", current)
		}
		time.Sleep(time.Millisecond)
	}
}

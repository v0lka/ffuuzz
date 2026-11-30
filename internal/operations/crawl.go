package operations

import (
	"context"
	"encoding/json"
	"errors"

	"ffuuzz/internal/crawler"
	"ffuuzz/internal/model"
)

// Crawl operations share manager validation across transports.
func (s *CrawlService) CrawlingEnabled() bool { return s.cfg.Crawler != nil }

func (s *CrawlService) Crawl(ctx context.Context, id string) (*model.CrawlJob, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if s.cfg.Crawler == nil {
		return nil, Fail("CRAWLER_UNAVAILABLE", "crawler is not configured", KindUnavailable)
	}
	j, err := s.cfg.Crawler.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if j == nil {
		return nil, Fail("NOT_FOUND", "crawl job not found", KindNotFound)
	}
	return j, nil
}

func (s *CrawlService) StopCrawl(ctx context.Context, id string) (*model.CrawlJob, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if !s.CrawlingEnabled() {
		return nil, Fail("CRAWLER_UNAVAILABLE", "crawler is not configured", KindUnavailable)
	}
	// Crawl IDs are immutable run IDs, so retries never address another crawl.
	if s.coordinator != nil && s.coordinator.RunStopEnabled() {
		if _, err := s.requestCrawlStop(ctx, id); err != nil {
			return nil, err
		}
		return s.cfg.Crawler.Get(ctx, id)
	}
	// The manager owns the atomic state transition; a preceding Get would race it.
	job, err := s.cfg.Crawler.Stop(ctx, id)
	if err == nil && job == nil {
		return nil, Fail("NOT_FOUND", "crawl job not found", KindNotFound)
	}
	return job, err
}

// Keep the original field order and ID spelling for legacy keyed receipts.
type CrawlStopAction struct {
	CrawlID    string `json:"crawl_id"`
	RequestKey string `json:"request_key,omitempty"`
}

func (s *CrawlService) SubmitCrawlStop(ctx context.Context, in CrawlStopAction) (*Operation, error) {
	id, err := NormalizeID(in.CrawlID)
	if err != nil {
		return nil, err
	}
	if s.coordinator.RunStopEnabled() {
		if in.RequestKey != "" {
			if old, err := s.coordinator.LookupRequest(ctx, in.RequestKey, "stop_crawl", in); err != nil || old != nil {
				return old, err
			}
		}
		return s.requestCrawlStop(ctx, id)
	}
	return s.coordinator.Submit(ctx, in.RequestKey, "stop_crawl", in, func(job context.Context) (string, error) {
		_, err := s.StopCrawl(job, id)
		return id, err
	})
}

func (s *CrawlService) requestCrawlStop(ctx context.Context, id string) (*Operation, error) {
	return s.coordinator.RequestRunStop(ctx, RunStopInput{Kind: "crawl", ResourceID: id, RunID: id})
}

// CrawlAction retains the original MCP fingerprint field order.
type CrawlAction struct {
	Config     model.CrawlConfig `json:"config"`
	RequestKey string            `json:"request_key"`
}

// Both transports accept the same durable command before starting discovery.
func (s *CrawlService) SubmitCrawlStart(ctx context.Context, in CrawlAction) (*Operation, error) {
	data, err := json.Marshal(in)
	if err != nil {
		return nil, Fail("INVALID_CRAWL", "invalid crawl configuration", KindInvalid)
	}
	if len(data) > MaxImportBytes+(64<<10) {
		return nil, Fail("BODY_TOO_LARGE", "crawl command exceeds input limit", KindTooLarge)
	}
	var owned CrawlAction
	if err := json.Unmarshal(data, &owned); err != nil {
		return nil, err
	}
	if previous, err := s.coordinator.LookupRequest(ctx, owned.RequestKey, "start_crawl", owned); err != nil || previous != nil {
		return previous, err
	}
	if !s.CrawlingEnabled() {
		return nil, Fail("CRAWLER_UNAVAILABLE", "crawler is not configured", KindUnavailable)
	}
	normalized, err := crawler.Normalize(owned.Config)
	if err != nil {
		return nil, Fail("INVALID_CRAWL", "invalid crawl configuration", KindInvalid)
	}
	return s.coordinator.Submit(ctx, owned.RequestKey, "start_crawl", owned, func(job context.Context) (string, error) {
		crawl, err := s.cfg.Crawler.Start(job, normalized)
		if errors.Is(err, crawler.ErrBusy) {
			return "", Fail("CRAWLER_BUSY", "a crawl is already running", KindConflict)
		}
		if errors.Is(err, crawler.ErrBrowserUnavailable) {
			return "", Fail("CRAWL_BROWSER_UNAVAILABLE", "Chrome/Chromium is missing or did not pass verification; install Google Chrome or configure FFUUZZ_CHROME_PATH as an absolute path to a trusted browser executable", KindUnavailable)
		}
		if err != nil {
			return "", err
		}
		return crawl.ID, nil
	})
}

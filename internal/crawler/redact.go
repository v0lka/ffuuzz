package crawler

import (
	"context"
	"errors"
	"net/url"
)

func safeError(err error) string {
	if errors.Is(err, context.Canceled) {
		return "crawl cancelled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "crawl deadline exceeded"
	}
	return "crawl failed: see server log"
}

func redactedURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	return u.String()
}

func querySuffix(u *url.URL) string {
	if u.RawQuery != "" {
		return "?" + u.RawQuery
	}
	return ""
}

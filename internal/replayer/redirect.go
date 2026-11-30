package replayer

import (
	"net/http"
	"net/url"
	"strings"
)

func sameReplayOrigin(a, b *url.URL) bool {
	if a == nil || b == nil || a.User != nil || b.User != nil {
		return false
	}
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if u.Scheme == "https" {
			return "443"
		}
		return "80"
	}
	return (a.Scheme == "http" || a.Scheme == "https") && a.Scheme == b.Scheme &&
		strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

// scopedReplayClient never mutates a shared client. Out-of-origin redirects
// remain observable as 3xx evidence without sending bodies, cookies or headers
// to the other origin. Existing stricter policies still apply within the scope.
func scopedReplayClient(client *http.Client, initial *url.URL) *http.Client {
	copyClient := *client
	previous := client.CheckRedirect
	copyClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if !sameReplayOrigin(initial, req.URL) || len(via) >= 10 {
			return http.ErrUseLastResponse
		}
		if previous != nil {
			if err := previous(req, via); err != nil {
				return err
			}
			// A callback can rewrite URL; it cannot widen the campaign's scope.
			if !sameReplayOrigin(initial, req.URL) {
				return http.ErrUseLastResponse
			}
		}
		return nil
	}
	return &copyClient
}

// The trusted base may contain credentials for direct replay callers. Preserve
// those credentials while rejecting a path that inserts or changes URL userinfo.
func sameReplayTarget(target, request *url.URL) bool {
	if target == nil || request == nil {
		return false
	}
	if (target.User == nil) != (request.User == nil) ||
		target.User != nil && target.User.String() != request.User.String() {
		return false
	}
	a, b := *target, *request
	a.User, b.User = nil, nil
	return sameReplayOrigin(&a, &b)
}

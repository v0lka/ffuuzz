package httputil

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// TargetPrefix validates an origin and optional raw path without rewriting it.
// Empty query/fragment delimiters also consume a path appended during replay.
func TargetPrefix(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || len(raw) > 8192 || strings.ContainsAny(raw, "?#\r\n\x00") {
		return nil, fmt.Errorf("target must be an HTTP(S) prefix without credentials, query or fragment, within 8192 bytes")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("target port must be between 1 and 65535")
		}
	}
	return u, nil
}

// RequestURL appends recorded path/query bytes to the configured target prefix.
// Repeated slashes, dot segments and percent escapes are meaningful fuzz inputs;
// callers validate their own trust boundary without cleaning or resolving paths.
func RequestURL(baseURL, path, query string, forceQuery bool) string {
	fullURL := baseURL + path
	if query != "" || forceQuery {
		fullURL += "?" + query
	}
	return fullURL
}

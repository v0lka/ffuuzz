package openapi

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
)

func operationBaseURL(doc *openapi3.T, pathItem *openapi3.PathItem, op *openapi3.Operation, override *url.URL) (*url.URL, error) {
	if override != nil {
		copyURL := *override
		return &copyURL, nil
	}
	var servers openapi3.Servers
	if op.Servers != nil && len(*op.Servers) > 0 {
		servers = *op.Servers
	} else if len(pathItem.Servers) > 0 {
		servers = pathItem.Servers
	} else {
		servers = doc.Servers
	}
	if len(servers) == 0 || servers[0] == nil {
		return &url.URL{Scheme: "http", Host: "localhost"}, nil
	}
	raw := servers[0].URL
	for name, variable := range servers[0].Variables {
		if variable != nil {
			raw = strings.ReplaceAll(raw, "{"+name+"}", variable.Default)
		}
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid server URL %q: %w", raw, err)
	}
	if parsed.IsAbs() && parsed.Hostname() != "" {
		return parseBaseOverride(raw)
	}
	return &url.URL{Scheme: "http", Host: "localhost", Path: parsed.Path, RawPath: parsed.RawPath}, nil
}

func parseBaseOverride(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("base_url must be an absolute http/https URL")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("base_url must not contain credentials, query or fragment")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("base_url port must be 1–65535")
		}
	}
	return u, nil
}

func portForBase(u *url.URL) int {
	if p, err := strconv.Atoi(u.Port()); err == nil && p > 0 {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return 443
	}
	return 80
}

func joinURLPath(basePath, operationPath string) string {
	left := strings.TrimSuffix(basePath, "/")
	right := "/" + strings.TrimPrefix(operationPath, "/")
	joined := left + right
	if joined == "" {
		return "/"
	}
	return joined
}

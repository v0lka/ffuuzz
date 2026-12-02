package db

import (
	"encoding/base64"
	"io"
	"strings"
)

// truncateBody decodes only the requested prefix and one lookahead byte.
func truncateBody(body string, limit int) (string, bool) {
	if limit <= 0 || limit >= base64.StdEncoding.DecodedLen(len(body)) {
		return body, false
	}
	data, err := io.ReadAll(io.LimitReader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(body)), int64(limit)+1))
	if err != nil {
		return "", true
	}
	if len(data) <= limit {
		return body, false
	}
	return base64.StdEncoding.EncodeToString(data[:limit]), true
}

package mitm

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strings"
)

// Normalize only the retained representation; the client's wire response is separate.
func recordedResponse(headers http.Header, body []byte, incomplete bool, limit int) (http.Header, []byte, bool, error) {
	owned := headers.Clone()
	if incomplete || len(body) == 0 || !strings.EqualFold(headers.Get("Content-Encoding"), "gzip") {
		return owned, body, incomplete, nil
	}
	plain, truncated, err := gunzipLimited(body, limit)
	if err != nil {
		// A failed decode retains the original bytes and their original metadata.
		return owned, body, incomplete, err
	}
	owned.Del("Content-Encoding")
	owned.Del("Content-Length")
	return owned, plain, truncated, nil
}

// Bound decompression before allocation; nonpositive limits retain legacy opt-out.
func gunzipLimited(b []byte, limit int) ([]byte, bool, error) {
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = r.Close() }()
	if limit <= 0 {
		out, err := io.ReadAll(r)
		return out, false, err
	}
	readLimit := int64(limit)
	if readLimit < 1<<63-1 {
		readLimit++
	}
	out, err := io.ReadAll(io.LimitReader(r, readLimit))
	if err != nil {
		return nil, false, err
	}
	if len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}

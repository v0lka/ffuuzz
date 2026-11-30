package harconv

import (
	"encoding/json"
	"testing"
)

func TestPostDataMimeTypeIsValidatedBeforeHeaderFallback(t *testing.T) {
	for _, media := range []string{"text/plain\r\nX-Probe: yes", "not a media type", "text/plain; charset=utf-8"} {
		doc := map[string]any{"log": map[string]any{"version": "1.2", "entries": []any{map[string]any{"startedDateTime": "2026-01-01T00:00:00Z", "time": 1, "request": map[string]any{"method": "POST", "url": "https://example.test/probe", "postData": map[string]any{"mimeType": media, "text": "value"}}, "response": map[string]any{"status": 200, "content": map[string]any{"text": "ok"}}}}}}
		raw, _ := json.Marshal(doc)
		rows, _, err := Parse(raw, Options{})
		if media == "text/plain; charset=utf-8" {
			if err != nil || len(rows) != 1 || rows[0].Entries[0].Request.Headers["Content-Type"][0] != media {
				t.Fatal("valid media type changed", err)
			}
		} else if err == nil {
			t.Fatal("invalid fallback media type accepted")
		}
	}
}

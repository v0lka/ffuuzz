package openapi

import (
	"context"
	"encoding/json"
	"testing"
)

func TestContentMediaTypesAreValidatedBeforeGeneratingRequests(t *testing.T) {
	for _, media := range []string{"text/plain\r\nX-Probe: yes", "not a media type", "application/json"} {
		for _, request := range []bool{false, true} {
			content := map[string]any{media: map[string]any{"schema": map[string]any{"type": "string"}, "example": "value"}}
			op := map[string]any{"responses": map[string]any{"200": map[string]any{"description": "ok"}}}
			if request {
				op["requestBody"] = map[string]any{"content": content}
			} else {
				op["responses"] = map[string]any{"200": map[string]any{"description": "ok", "content": content}}
			}
			doc := map[string]any{"openapi": "3.0.3", "info": map[string]any{"title": "fixture", "version": "1"}, "servers": []any{map[string]any{"url": "https://example.test"}}, "paths": map[string]any{"/probe": map[string]any{"post": op}}}
			raw, _ := json.Marshal(doc)
			_, _, err := ImportContext(context.Background(), raw, Options{})
			if (err == nil) != (media == "application/json") {
				t.Fatalf("media=%q request=%v err=%v", media, request, err)
			}
		}
	}
}

package localmodel

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// A short genuine inference isolates the final file/cache guards. It is not
// another full HTTP role acceptance or an independent task-accounting probe.
func TestLiveReviewedManagedEngineSmoke(t *testing.T) {
	if os.Getenv("FFUUZZ_LIVE_MANAGED_SMOKE") != "1" {
		t.Skip("explicit reviewed native runtime required")
	}
	root := os.Getenv("FFUUZZ_MANAGED_MODEL_CACHE")
	if root == "" {
		t.Fatal("explicit prepared private cache required")
	}
	m := New(root)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		if err := m.Close(cleanup); err != nil {
			t.Error(err)
		}
	})
	endpoint, key, err := m.Connection()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Ready(ctx); err != nil {
		t.Fatal("native managed readiness failed", m.Status().ErrorCode)
	}
	body, _ := json.Marshal(map[string]any{"model": ModelID, "messages": []map[string]string{{"role": "user", "content": "Reply with OK."}}, "max_tokens": 32, "temperature": 0})
	r, _ := http.NewRequestWithContext(ctx, "POST", endpoint+"/chat/completions", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+key)
	client := &http.Client{Timeout: 90 * time.Second, Transport: m.Wrap(&http.Transport{DialContext: m.DialContext})}
	response, err := client.Do(r)
	if err != nil {
		t.Fatal("native inference transport failed")
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil || response.StatusCode != 200 {
		t.Fatal("native inference failed", response.StatusCode)
	}
	var result struct {
		Choices []struct {
			Finish  string `json:"finish_reason"`
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			Input  int `json:"prompt_tokens"`
			Output int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(data, &result) != nil || len(result.Choices) != 1 || result.Choices[0].Finish != "stop" || strings.TrimSpace(result.Choices[0].Message.Content) == "" || result.Usage.Output > 32 {
		t.Fatal("incomplete native smoke response")
	}
	socket := m.socket
	if err := m.Unload(); err != nil {
		t.Fatal(err)
	}
	connection, err := net.DialTimeout("unix", socket, 100*time.Millisecond)
	if err == nil {
		_ = connection.Close()
		t.Fatal("owned engine still listens after unload")
	}
	t.Logf("reviewed native engine smoke PASS: input=%d output=%d; loaded on demand and unloaded", result.Usage.Input, result.Usage.Output)
}

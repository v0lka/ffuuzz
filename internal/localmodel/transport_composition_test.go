package localmodel

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ffuuzz/internal/config"
	"ffuuzz/internal/llm"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

// Exercise the real registry/SDK/buffering/manager chain, rather than assuming
// that an arbitrary RoundTripper owns a response through its final body byte.
func TestManagedProviderKeepsUnloadBlockedWhileReadingResponse(t *testing.T) {
	for _, cancelRequest := range []bool{false, true} {
		t.Run(map[bool]string{false: "complete", true: "cancel"}[cancelRequest], func(t *testing.T) {
			m := fixtureManager(t)
			if err := m.Ready(context.Background()); err != nil {
				t.Fatal(err)
			}
			m.mu.Lock()
			work := m.process.Dir
			m.mu.Unlock()
			release := filepath.Join(work, "release-response")
			t.Cleanup(func() { _ = os.WriteFile(release, nil, 0600) })
			cfg := config.DefaultConfig().LLM
			cfg.Enabled, cfg.Mode = true, "managed"
			registry, err := llm.NewRegistry(cfg, nil, zerolog.Nop(), m)
			if err != nil {
				t.Fatal(err)
			}
			provider, err := registry.Get("default")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			result := make(chan error, 1)
			go func() {
				text, err := provider.GenerateDescription(ctx, triage.LLMDescriptionRequest{})
				if err == nil && text != "Advisory text." {
					err = errors.New("description changed")
				}
				result <- err
			}()
			deadline := time.Now().Add(3 * time.Second)
			for {
				if _, err := os.Stat(filepath.Join(work, "response-headers-sent")); err == nil {
					break
				}
				select {
				case err := <-result:
					t.Fatal("request ended before partial response", err)
				default:
				}
				if time.Now().After(deadline) {
					t.Fatal("fixture did not flush headers")
				}
				time.Sleep(time.Millisecond)
			}
			if m.Status().ActiveRequests != 1 {
				t.Fatal("body read released active request early")
			}
			if err := m.Unload(); !errors.Is(err, ErrBusy) {
				t.Fatal("unloaded during response body", err)
			}
			if cancelRequest {
				cancel()
			} else if err := os.WriteFile(release, nil, 0600); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-result:
				if cancelRequest && !errors.Is(err, context.Canceled) || !cancelRequest && err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("response did not finish")
			}
			if m.Status().ActiveRequests != 0 {
				t.Fatal("request slot leaked")
			}
			if err := m.Unload(); err != nil {
				t.Fatal("idle engine did not unload", err)
			}
		})
	}
}

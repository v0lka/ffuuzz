package config

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestLoadTimeoutSafety(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, key := range []string{"FFUUZZ_REQ_TIMEOUT", "FFUUZZ_SHUTDOWN_TIMEOUT", "FFUUZZ_TLS_HANDSHAKE_TIMEOUT", "FFUUZZ_LLM_TIMEOUT"} {
		t.Setenv(key, "")
	}
	for _, tc := range []struct {
		key      string
		get      func(*Config) time.Duration
		fallback time.Duration
	}{
		{"FFUUZZ_REQ_TIMEOUT", func(c *Config) time.Duration { return c.ReqTimeout }, 3 * time.Second},
		{"FFUUZZ_SHUTDOWN_TIMEOUT", func(c *Config) time.Duration { return c.ShutdownTimeout }, 30 * time.Second},
		{"FFUUZZ_TLS_HANDSHAKE_TIMEOUT", func(c *Config) time.Duration { return c.TLS.HandshakeTimeout }, 10 * time.Second},
		{"FFUUZZ_LLM_TIMEOUT", func(c *Config) time.Duration { return c.LLM.Timeout }, 120 * time.Second},
	} {
		for _, value := range []string{"0", "-1s", "9223372036854775807s", "bad"} {
			t.Run(tc.key+"/"+value, func(t *testing.T) {
				t.Setenv(tc.key, value)
				cfg, err := Load(nil)
				if err != nil {
					t.Fatal(err)
				}
				if got := tc.get(cfg); got != tc.fallback {
					t.Fatalf("unsafe timeout accepted: %v, want fallback %v", got, tc.fallback)
				}
			})
		}
		t.Run(tc.key+"/valid", func(t *testing.T) {
			t.Setenv(tc.key, "1500ms")
			cfg, err := Load(nil)
			if err != nil || tc.get(cfg) != 1500*time.Millisecond {
				t.Fatalf("valid timeout lost: cfg=%v err=%v", cfg, err)
			}
		})
	}
	for _, value := range []string{"1ns", "601s"} {
		t.Run("LLM_range/"+value, func(t *testing.T) {
			t.Setenv("FFUUZZ_LLM_TIMEOUT", value)
			cfg, err := Load(nil)
			if err != nil || cfg.LLM.Timeout != 120*time.Second {
				t.Fatalf("provider timeout validation bypassed: cfg=%v err=%v", cfg, err)
			}
		})
	}
}

func TestLoadRejectsInvalidFlagValues(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, args := range [][]string{{"-max-body", "0"}, {"-max-body", "-1"}, {"-cert-cache-size", "-1"}, {"-llm-provider", "unknown"}, {"-llm-model", "bad model"}} {
		t.Run(fmt.Sprint(args), func(t *testing.T) {
			if cfg, err := Load(args); err == nil || cfg != nil {
				t.Fatalf("invalid flags accepted: cfg=%v err=%v", cfg, err)
			}
		})
	}
	if _, err := Load([]string{"-cert-cache-size", "0"}); err != nil {
		t.Fatalf("zero/default certificate capacity rejected: %v", err)
	}
}

// Startup and configuration saving must agree about malformed file syntax.
func TestLoadRejectsMalformedDotEnvWithoutExposingItsContents(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile(".env", []byte("FFUUZZ_LLM_API_KEY=\"PRIVATE_VALUE\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if cfg, err := Load(nil); cfg != nil || err == nil || strings.Contains(err.Error(), "PRIVATE_VALUE") {
		t.Fatal("malformed dotenv was ignored or exposed", err)
	}
}

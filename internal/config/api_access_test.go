package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAPINetworkAccessRequiresToken(t *testing.T) {
	key := strings.Repeat("private-token-", 3)
	for _, tc := range []struct {
		addr, token string
		origins     []string
		valid       bool
	}{
		{"127.0.0.1:8081", "", nil, true}, {"localhost:8081", "", nil, true}, {"[::1]:8081", "", nil, true},
		{"0.0.0.0:8081", "", nil, false}, {":8081", "", nil, false}, {"[::]:8081", "", nil, false},
		{"app.example:8081", "", nil, false}, {"0.0.0.0:8081", key, nil, true},
		{"127.0.0.1:8081", "short", nil, false}, {"127.0.0.1:8081", key + "\x01", nil, false},
		{"127.0.0.1:8081", key, []string{"https://ffuuzz.example"}, true},
		{"127.0.0.1:8081", key, []string{"https://*.example"}, false},
		{"127.0.0.1:8081", key, []string{"https://user:secret@example"}, false},
		{"127.0.0.1:8081", key, []string{"https://example/path"}, false},
		{"127.0.0.1:99999", key, nil, false},
	} {
		if err := ValidateAPIAccess(tc.addr, tc.token, tc.origins); (err == nil) != tc.valid {
			t.Errorf("address=%s valid=%v: %v", tc.addr, tc.valid, err)
		}
	}
	t.Setenv("FFUUZZ_API_TOKEN", key)
	t.Setenv("FFUUZZ_API_ORIGINS", "https://ffuuzz.example,http://localhost:5173")
	cfg, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIToken != key || len(cfg.APIOrigins) != 2 {
		t.Fatal("access settings were not loaded")
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), key) {
		t.Fatal("API token serialized")
	}
}

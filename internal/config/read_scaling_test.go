package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReadScalingConfigOptInAndSecretRedaction(t *testing.T) {
	for _, interval := range []string{"0s", "5s", "1h", "1ms", "-1s", "2h", "invalid"} {
		t.Run(interval, func(t *testing.T) {
			t.Setenv("FFUUZZ_DB_READ_REPLICA_URI", "postgres://user:secret-canary@replica/database")
			t.Setenv("FFUUZZ_DB_DASHBOARD_REFRESH", interval)
			cfg := DefaultConfig()
			err := cfg.loadReadScaling()
			valid := interval == "0s" || interval == "5s" || interval == "1h"
			if (err == nil) != valid {
				t.Fatalf("invalid interval validation: %v", err)
			}
			data, _ := json.Marshal(cfg)
			if strings.Contains(string(data), "secret-canary") {
				t.Fatal("replica credential leaked through configuration")
			}
		})
	}
}

package config

import "testing"

func TestPerformanceSettings(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		valid       bool
	}{
		{"FFUUZZ_MAX_CAMPAIGNS", "2", true}, {"FFUUZZ_MAX_CAMPAIGNS", "0", false},
		{"FFUUZZ_MAX_WORKERS", "64", true}, {"FFUUZZ_MAX_WORKERS", "1025", false},
		{"FFUUZZ_GLOBAL_RPS", "100", true}, {"FFUUZZ_GLOBAL_RPS", "0", false},
		{"FFUUZZ_DB_MAX_OPEN_CONNS", "1", false}, {"FFUUZZ_DB_MAX_IDLE_CONNS", "33", false},
		{"FFUUZZ_DB_CONN_MAX_LIFETIME", "5m", true}, {"FFUUZZ_DB_CONN_MAX_IDLE_TIME", "-1s", false},
		{"FFUUZZ_GLOBAL_RPS", "unlimited", false},
		{"FFUUZZ_ADAPTIVE_RPS", "true", true}, {"FFUUZZ_ADAPTIVE_RPS", "false", true}, {"FFUUZZ_ADAPTIVE_RPS", "yes", false}, {"FFUUZZ_ADAPTIVE_RPS", "", false},
	} {
		t.Run(tc.name+tc.value, func(t *testing.T) {
			t.Setenv(tc.name, tc.value)
			_, err := Load(nil)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v error=%v", tc.valid, err)
			}
		})
	}
}

func TestAdaptiveRateDefaultsAndDisable(t *testing.T) {
	if !DefaultConfig().Runtime.AdaptiveRPS {
		t.Fatal("adaptive pacing should be enabled by default")
	}
	t.Setenv("FFUUZZ_ADAPTIVE_RPS", "false")
	cfg, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Runtime.AdaptiveRPS {
		t.Fatal("disable ignored")
	}
}

package config

import "testing"

func TestFindingBatchConfiguration(t *testing.T) {
	if DefaultConfig().BatchFindings {
		t.Fatal("finding batching must remain opt-in")
	}
	for _, value := range []string{"true", "false", "", "invalid"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("FFUUZZ_BATCH_FINDINGS", value)
			cfg, err := Load(nil)
			valid := value == "true" || value == "false"
			if (err == nil) != valid || (err == nil && cfg.BatchFindings != (value == "true")) {
				t.Fatal(value, cfg, err)
			}
		})
	}
}

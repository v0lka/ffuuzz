package config

import "testing"

// Invalid or missing input must never silently disable certificate verification.
func TestUpstreamTLSDefaults(t *testing.T) {
	for _, tc := range []struct {
		name      string
		values    map[string]string
		wantSkip  bool
		wantError bool
	}{
		{name: "omitted"},
		{name: "invalid", values: map[string]string{"FFUUZZ_TLS_SKIP_VERIFY": "invalid"}, wantError: true},
		{name: "explicit opt out", values: map[string]string{"FFUUZZ_TLS_SKIP_VERIFY": "true"}, wantSkip: true},
		{name: "explicit verification", values: map[string]string{"FFUUZZ_TLS_SKIP_VERIFY": "false"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, errs := ParseSettings(tc.values)
			if cfg.TLSSkipVerify != tc.wantSkip || (len(errs) != 0) != tc.wantError {
				t.Fatalf("skip=%v errors=%v", cfg.TLSSkipVerify, errs)
			}
		})
	}
}

// Explicit flags retain precedence over the environment's test-only opt out.
func TestTLSFlagRestoresVerification(t *testing.T) {
	t.Setenv("FFUUZZ_TLS_SKIP_VERIFY", "true")
	cfg, err := Load([]string{"-tls-skip-verify=false"})
	if err != nil || cfg.TLSSkipVerify {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
}

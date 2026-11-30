package operations

import "testing"

// Base URLs are prefixes; a query would consume the recorded request path during replay.
func TestCampaignTargetRejectsBaseQuery(t *testing.T) {
	for _, suffix := range []string{"?fixed=1", "?", "?fixed=%2Fusers", "#", "#fragment"} {
		t.Run(suffix, func(t *testing.T) {
			cfg := creationConfig()
			cfg.Target.BaseURL = "https://target.invalid/api" + suffix
			if err := ValidateCampaignConfig(&cfg); err == nil {
				t.Fatal("base query accepted", suffix)
			}
		})
	}
	// Encoded delimiters are legitimate path data and must remain valid.
	for _, path := range []string{"/api", "/a%3Fb%23c", "/files/a%2Fb", "/a%25b"} {
		t.Run(path, func(t *testing.T) {
			cfg := creationConfig()
			cfg.Target.BaseURL = "https://target.invalid" + path
			if err := ValidateCampaignConfig(&cfg); err != nil {
				t.Fatal("escaped base path rejected", err)
			}
		})
	}
}

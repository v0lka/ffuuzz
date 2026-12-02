package operations

import (
	"ffuuzz/internal/model"
	"testing"
)

// Transport-independent validation rejects every unusable extraction shape.
func TestCampaignExtractionValidation(t *testing.T) {
	for _, rule := range []model.ExtractionRule{
		{Name: "token", Source: "body", Regex: "["}, {Name: "token", Source: "body", Regex: "abc"},
		{Name: "token", Source: "unknown", Regex: "(x)"}, {Name: "", Source: "body", Regex: "(x)"},
		{Name: "token", Source: "header", Regex: "(x)"},
	} {
		cfg := creationConfig()
		cfg.ExtractionRules = []model.ExtractionRule{rule}
		if err := ValidateCampaignConfig(&cfg); err == nil {
			t.Fatal("accepted invalid extraction", rule)
		}
	}
}

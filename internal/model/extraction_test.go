package model

import (
	"strings"
	"testing"
)

func TestExtractionRuleAdmission(t *testing.T) {
	valid := ExtractionRule{Name: "token", Source: "header", Header: "X-Token", Regex: "(.*)"}
	for _, change := range []func(*ExtractionRule){
		func(r *ExtractionRule) { r.Name = "" }, func(r *ExtractionRule) { r.Name = "bad{{name}}" },
		func(r *ExtractionRule) { r.Source = "unknown" }, func(r *ExtractionRule) { r.Header = "" },
		func(r *ExtractionRule) { r.Header = "X-Token\r\nInjected" }, func(r *ExtractionRule) { r.Regex = "[" },
		func(r *ExtractionRule) { r.Regex = "" }, func(r *ExtractionRule) { r.Regex = "no-capture" },
		func(r *ExtractionRule) { r.Regex = strings.Repeat("x", 4097) },
	} {
		rule := valid
		change(&rule)
		if err := ValidateExtractionRules([]ExtractionRule{rule}); err == nil {
			t.Fatalf("accepted invalid rule: %+v", rule)
		}
	}
	// Ordered rules may intentionally overwrite the same variable.
	if err := ValidateExtractionRules([]ExtractionRule{valid, valid, {Name: "token", Source: "body", Regex: "(fresh)"}}); err != nil {
		t.Fatal(err)
	}
}

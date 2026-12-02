package model

import (
	"fmt"
	"regexp"
	"strings"
)

var extractionName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,127}$`)

// Compile rejects unusable rules before a session can send any target traffic.
func (r ResponseExtractionRule) Compile() (*regexp.Regexp, error) {
	if !extractionName.MatchString(r.Name) {
		return nil, fmt.Errorf("invalid extraction variable name")
	}
	if r.Source != "body" && r.Source != "header" {
		return nil, fmt.Errorf("extraction source must be body or header")
	}
	if r.Source == "header" {
		if len(r.Header) == 0 || len(r.Header) > 256 {
			return nil, fmt.Errorf("invalid extraction header name")
		}
		for _, c := range r.Header {
			validToken := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", c)
			if c > 127 || !validToken {
				return nil, fmt.Errorf("invalid extraction header name")
			}
		}
	}
	if len(r.Regex) == 0 || len(r.Regex) > 4096 {
		return nil, fmt.Errorf("extraction regex must contain 1–4096 bytes")
	}
	compiled, err := regexp.Compile(r.Regex)
	if err != nil {
		return nil, fmt.Errorf("invalid extraction regex")
	}
	if compiled.NumSubexp() == 0 {
		return nil, fmt.Errorf("extraction regex requires a capture group")
	}
	return compiled, nil
}

// ValidateExtractionRules shares admission across campaign creation, edits and starts.
func ValidateExtractionRules(rules []ExtractionRule) error {
	if len(rules) > 64 {
		return fmt.Errorf("at most 64 extraction rules are supported")
	}
	for i, r := range rules {
		if _, err := ResponseExtractionRule(r).Compile(); err != nil {
			return fmt.Errorf("extraction_rules[%d]: %w", i, err)
		}
	}
	return nil
}

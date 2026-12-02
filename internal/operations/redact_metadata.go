package operations

import (
	"bytes"
	"encoding/json"

	"ffuuzz/internal/model"
)

// This public contract excludes traffic text, dynamic JSON keys and rule inputs.
// Adding a field to FindingDetails does not automatically expose it to a model.
type redactedFindingDetails struct {
	ML                  *model.MLScore             `json:"ml,omitempty"`
	BaselineMs          int64                      `json:"baseline_ms,omitempty"`
	ObservedMs          int64                      `json:"observed_ms,omitempty"`
	TimeoutMs           int64                      `json:"timeout_ms,omitempty"`
	HTTPStatus          int                        `json:"http_status,omitempty"`
	TimeoutPhase        string                     `json:"timeout_phase,omitempty"`
	TimeoutEvidence     *model.TimeoutEvidence     `json:"timeout_evidence,omitempty"`
	ServerErrorEvidence *model.ServerErrorEvidence `json:"server_error_evidence,omitempty"`
	FormalEvidence      *model.FormalEvidence      `json:"formal_evidence,omitempty"`
	Minimization        *model.MinimizationInfo    `json:"minimization,omitempty"`
	Grouping            *model.GroupingEvidence    `json:"grouping,omitempty"`
	RuleID              string                     `json:"rule_id,omitempty"`
	LatencyThresholdMs  float64                    `json:"latency_threshold_ms,omitempty"`
	ReflectionEncoding  string                     `json:"reflection_encoding,omitempty"`
	CORSCredentialsSent bool                       `json:"cors_credentials_sent,omitempty"`
	Statistics          *model.BaselineComparison  `json:"statistics,omitempty"`
	MatchOffset         int                        `json:"match_offset,omitempty"`
	BodyTotalSize       int                        `json:"body_total_size,omitempty"`
	BaselineStatus      int                        `json:"baseline_status,omitempty"`
	BaselineSize        int                        `json:"baseline_size,omitempty"`
	ObservedSize        int                        `json:"observed_size,omitempty"`
	SizeDeltaPercent    float64                    `json:"size_delta_percent,omitempty"`
	BaselineSizeStdDev  float64                    `json:"baseline_size_stddev,omitempty"`
	SizeStdDevs         float64                    `json:"size_stddevs,omitempty"`
	HeaderName          string                     `json:"header_name,omitempty"`
	HeaderChange        string                     `json:"header_change,omitempty"`
	ConnectionErrorKind string                     `json:"connection_error_kind,omitempty"`
	ReflectionOffset    int                        `json:"reflection_offset,omitempty"`
	ExchangeIndex       int                        `json:"exchange_index,omitempty"`
}

// Decode into the allowlist before recursively redacting retained proof samples.
func redactFindingDetails(value any) any {
	data, err := json.Marshal(value)
	if err != nil {
		return map[string]any{}
	}
	var details redactedFindingDetails
	if json.Unmarshal(data, &details) != nil {
		return map[string]any{}
	}
	details.ML = model.SafeMLScore(details.ML)
	data, err = json.Marshal(details)
	if err != nil {
		return map[string]any{}
	}
	var out any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&out) != nil {
		return map[string]any{}
	}
	return out
}

// Campaigns and replay artifacts expose detector settings without literal rule inputs.
func redactAnomalyConfig(value any) map[string]any {
	config, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]any)
	for key, value := range config {
		switch key {
		case "detect_5xx", "detect_status_code_changes", "detect_response_size", "detect_header_changes",
			"detect_diff", "detect_connection_resets", "detect_redirects", "detect_reflections":
			if _, ok := value.(bool); ok {
				out[key] = value
			}
		case "latency_multiplier", "latency_min_ms", "latency_min_delta_ms", "response_size_percent",
			"response_size_stddev", "response_size_min_delta":
			if _, ok := value.(json.Number); ok {
				out[key] = value
			}
		case "status_code_whitelist", "status_code_blacklist":
			codes, _ := value.([]any)
			var safe []int64
			for _, value := range codes {
				number, ok := value.(json.Number)
				if !ok {
					continue
				}
				if code, err := number.Int64(); err == nil && code >= 100 && code <= 599 {
					safe = append(safe, code)
				}
			}
			if len(safe) > 0 {
				out[key] = safe
			}
		}
	}
	return out
}

// One policy covers finding previews, recordings, campaign resources and reports.
// Whole containers are omitted so array/map types remain valid on typed rereads.
func privateReplayMetadata(key string) bool {
	switch key {
	case "schema_hints", "regex_pattern", "regex_patterns", "from_regex", "diff_ignore_json_paths",
		"baseline_header_value", "observed_header_value", "reflected_input", "reflection_context", "reflection_marker",
		"grammar_bnf", "header_dictionary", "header_endpoint_dictionary", "mutation_trace", "xml_xxe_uri",
		"extraction_rules", "formal_extraction_rules", "timeout_extraction_rules", "server_error_extraction_rules":
		return true
	}
	return false
}

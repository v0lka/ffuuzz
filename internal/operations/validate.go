package operations

import (
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strings"

	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/httputil"
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/stateful"
)

// validateCampaignConfig checks that campaign config parameters are logically
// valid. It also normalises EndpointWeights (uppercasing Method and applying
// endpoint.NormalizePath to Path), mutating cfg in place via the pointer.
func ValidateCampaignConfig(cfg *model.CampaignConfig) error {
	if err := model.ValidateExtractionRules(cfg.ExtractionRules); err != nil {
		return err
	}
	if _, err := cfg.Reproducibility.Duration(); err != nil {
		return err
	}
	if cfg.LLMBackend != "" && !llmBackendID.MatchString(cfg.LLMBackend) {
		return fmt.Errorf("invalid LLM backend identifier")
	}
	if _, err := model.ResolveMLConfig(cfg.ML); err != nil {
		return err
	}
	m := cfg.Mutations
	if _, err := mutate.ResolveLLMMutationConfig(m.LLM); err != nil {
		return err
	}
	// One catalog validates all explicit names, duplicates and operator prerequisites.
	if err := mutate.ValidateOperatorSelections(m); err != nil {
		return err
	}
	// Exploration shares inference and sequence replay; a filter must actually select it.
	if m.StateMachine && (!m.Sequence || !m.DependencyInference) {
		return fmt.Errorf("state_machine requires sequence and dependency_inference")
	}
	if m.StateMachine && len(m.Seq) > 0 {
		selected := false
		for _, op := range m.Seq {
			selected = selected || op == "state_explore"
		}
		if !selected {
			return fmt.Errorf("state_machine requires state_explore in sequence_operators")
		}
	}
	if _, err := stateful.ResolveExplorationLimits(m.StateMachineLimits); err != nil {
		return err
	}
	if !m.StateMachine && m.StateMachineLimits != (model.StateMachineLimits{}) {
		return fmt.Errorf("state_machine_limits require state_machine")
	}
	if m.DependencyInference && (m.MaxSequenceLen < 0 || m.MaxSequenceLen > stateful.MaxSteps) {
		return fmt.Errorf("dependency inference supports max_sequence_len 0 (default) or 1–%d", stateful.MaxSteps)
	}
	if m.GraphQLMaxDepth < 0 || m.GraphQLMaxDepth > 64 || m.GraphQLMaxAliases < 0 || m.GraphQLMaxAliases > 64 || m.GraphQLMaxBatch < 0 || m.GraphQLMaxBatch > 16 {
		return fmt.Errorf("GraphQL limits must be 0 (default), depth/aliases 1–64, batch 1–16")
	}
	if m.Grammar && m.GrammarBNF != "" {
		g, err := mutate.ParseBNF(m.GrammarBNF)
		if err != nil {
			return fmt.Errorf("invalid grammar: %w", err)
		}
		start := m.GrammarStart
		if start == "" {
			start = "start"
		}
		if err := g.ValidateStart(start); err != nil {
			return err
		}
	}
	if cfg.Baseline.MaxAgeSeconds < 0 || cfg.Baseline.MaxAgeSeconds > 86400 {
		return fmt.Errorf("baseline.max_age_seconds must be between 0 (default) and 86400")
	}
	if _, err := httputil.TargetPrefix(cfg.Target.BaseURL); err != nil {
		return fmt.Errorf("target.base_url: %w", err)
	}
	if cfg.Limits.Workers <= 0 {
		return fmt.Errorf("limits.workers must be > 0")
	}
	if cfg.Limits.RPS <= 0 {
		return fmt.Errorf("limits.rps must be > 0")
	}
	if _, err := model.RequestTimeout(cfg.Limits.ReqTimeoutMs); err != nil {
		return fmt.Errorf("limits.req_timeout_ms: %w", err)
	}
	if cfg.Limits.DurationSec <= 0 && cfg.Limits.MaxTests <= 0 {
		return fmt.Errorf("at least one of limits.duration_sec or limits.max_tests must be > 0")
	}
	if math.IsNaN(cfg.Mutations.Intensity) || math.IsInf(cfg.Mutations.Intensity, 0) || cfg.Mutations.Intensity < 0 || cfg.Mutations.Intensity > 1 {
		return fmt.Errorf("mutations.intensity must be between 0 and 1")
	}
	if cfg.Limits.MinTestsPerEndpoint < 0 {
		return fmt.Errorf("limits.min_tests_per_endpoint must be >= 0")
	}
	if math.IsNaN(cfg.Limits.SequenceShare) || math.IsInf(cfg.Limits.SequenceShare, 0) || cfg.Limits.SequenceShare < 0 || cfg.Limits.SequenceShare > 1 {
		return fmt.Errorf("limits.sequence_share must be between 0 and 1")
	}
	for _, v := range []float64{cfg.Anomaly.LatencyMultiplier, cfg.Anomaly.ResponseSizePercent, cfg.Anomaly.ResponseSizeStdDev} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return fmt.Errorf("anomaly thresholds must be finite and >= 0")
		}
	}
	if cfg.Anomaly.LatencyMultiplier > 0 && cfg.Anomaly.LatencyMultiplier <= 1 {
		return fmt.Errorf("anomaly.latency_multiplier must be 0 or > 1")
	}
	if cfg.Anomaly.LatencyMinMs < 0 || cfg.Anomaly.LatencyMinDeltaMs < 0 || cfg.Anomaly.ResponseSizeMinDelta < 0 {
		return fmt.Errorf("anomaly absolute thresholds must be >= 0")
	}
	if len(cfg.Anomaly.RegexPatterns) > 64 || len(cfg.Anomaly.DiffIgnoreJSONPaths) > 64 {
		return fmt.Errorf("anomaly pattern/path limit is 64")
	}
	for _, pattern := range cfg.Anomaly.RegexPatterns {
		if len(pattern) > 4096 {
			return fmt.Errorf("anomaly regex is too long")
		}
		if _, err := regexp.Compile(pattern); err != nil {
			return fmt.Errorf("invalid anomaly regex: %w", err)
		}
	}
	for _, path := range cfg.Anomaly.DiffIgnoreJSONPaths {
		if len(path) > 2048 || (path != "" && !strings.HasPrefix(path, "/")) {
			return fmt.Errorf("diff ignore paths must be JSON Pointers")
		}
	}
	if marker := cfg.Anomaly.ReflectionMarker; marker != "" && (len(marker) < 8 || len(marker) > 256) {
		return fmt.Errorf("reflection_marker must contain 8–256 bytes")
	}
	for _, codes := range [][]int{cfg.Anomaly.StatusCodeWhitelist, cfg.Anomaly.StatusCodeBlacklist} {
		if len(codes) > 500 {
			return fmt.Errorf("too many status codes")
		}
		for _, code := range codes {
			if code < 100 || code > 599 {
				return fmt.Errorf("anomaly status codes must be 100–599")
			}
		}
	}
	for i := range cfg.Limits.EndpointWeights {
		ew := &cfg.Limits.EndpointWeights[i]
		if ew.Path == "" {
			return fmt.Errorf("limits.endpoint_weights[%d].path must not be empty", i)
		}
		if math.IsNaN(ew.Weight) || math.IsInf(ew.Weight, 0) || ew.Weight < 0 {
			return fmt.Errorf("limits.endpoint_weights[%d].weight must be >= 0", i)
		}
		if ew.Method != "" {
			method := strings.ToUpper(ew.Method)
			if !ValidHTTPMethod(method) {
				return fmt.Errorf("limits.endpoint_weights[%d].method %q is not a valid HTTP method", i, ew.Method)
			}
			ew.Method = method
		}
		ew.Path = endpoint.NormalizePath(ew.Path)
	}
	return validateBudgets(*cfg)
}

// validHTTPMethod reports whether m is a recognised HTTP method.
func ValidHTTPMethod(m string) bool {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions,
		http.MethodConnect, http.MethodTrace:
		return true
	}
	return false
}

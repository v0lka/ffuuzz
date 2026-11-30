package anomaly

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/model"
)

const MaxBaselineSnapshotBytes = 64 << 10

type BaselineScope struct {
	Session         model.RecordingSession
	ExchangeIndex   int
	TargetURL       string
	TimeoutMs       int64
	StopRedirect    bool
	ExtractionRules []model.ResponseExtractionRule
	IgnoreJSONPaths []string
	MaxAgeSeconds   int
}

func (scope BaselineScope) policy() model.CampaignConfig {
	var rules []model.ExtractionRule
	for _, rule := range scope.ExtractionRules {
		rules = append(rules, model.ExtractionRule(rule))
	}
	return model.CampaignConfig{Target: model.TargetURL{BaseURL: scope.TargetURL}, Limits: model.CampaignLimits{ReqTimeoutMs: scope.TimeoutMs}, Anomaly: model.AnomalyConfig{DetectRedirects: scope.StopRedirect, DiffIgnoreJSONPaths: scope.IgnoreJSONPaths}, ExtractionRules: rules, Baseline: model.BaselineConfig{MaxAgeSeconds: scope.MaxAgeSeconds}}
}

func baselineHash(value string) string {
	hash := sha256.Sum256([]byte(value))
	return hex.EncodeToString(hash[:])
}

// BaselineRequestKey retains exact inputs and preparation, hashing secrets.
// Parametric endpoint grouping alone is insufficient for baseline identity.
func BaselineRequestKey(scope BaselineScope) (string, error) {
	if scope.ExchangeIndex < 0 || scope.ExchangeIndex >= len(scope.Session.Entries) || scope.TargetURL == "" || scope.TimeoutMs < 1 {
		return "", fmt.Errorf("invalid baseline scope")
	}
	type headerInput struct {
		NameHash    string
		ValueHashes []string
	}
	type input struct {
		Method        string             `json:"method"`
		Path          string             `json:"path"`
		Query         string             `json:"query"`
		Headers       []headerInput      `json:"headers"`
		BodyHash      string             `json:"body_hash"`
		BodyTruncated bool               `json:"body_truncated"`
		HTTP1Framing  string             `json:"http1_framing,omitempty"`
		ReplayState   *model.ReplayState `json:"replay_state"`
		ForceQuery    bool               `json:"force_query,omitempty"`
	}
	inputs := make([]input, scope.ExchangeIndex+1)
	for i, ex := range scope.Session.Entries[:scope.ExchangeIndex+1] {
		var names []string
		for name := range ex.Request.Headers {
			names = append(names, name)
		}
		sort.Strings(names)
		var headers []headerInput
		for _, name := range names {
			row := headerInput{NameHash: baselineHash(name)}
			for _, value := range ex.Request.Headers[name] {
				row.ValueHashes = append(row.ValueHashes, baselineHash(value))
			}
			headers = append(headers, row)
		}
		inputs[i] = input{baselineHash(ex.Request.Method), baselineHash(ex.Request.Path), baselineHash(ex.Request.Query), headers, baselineHash(ex.Request.BodyB64), ex.Request.BodyTruncated, ex.Request.HTTP1Framing, ex.ReplayState, ex.Request.ForceQuery}
	}
	ignored := append([]string(nil), scope.IgnoreJSONPaths...)
	sort.Strings(ignored)
	identity := struct {
		Version    int
		Recording  string
		Target     string
		TimeoutMs  int64
		Redirect   bool
		Inputs     []input
		Rules      []model.ResponseExtractionRule
		IgnoreJSON []string
		Context    string
	}{model.BaselineSchemaVersion, scope.Session.ID, scope.TargetURL, scope.TimeoutMs, scope.StopRedirect, inputs, scope.ExtractionRules, ignored, scope.policy().BaselineContextHash()}
	data, err := json.Marshal(identity)
	if err != nil {
		return "", err
	}
	return baselineHash(string(data)), nil
}

// BuildBaselineSnapshot summarizes already collected controls. It never sends
// requests and never converts historical metadata back into live controls.
func BuildBaselineSnapshot(campaignID string, scope BaselineScope, baseline *BaselineEntry, measuredAt time.Time, maxAge time.Duration) (model.BaselineSnapshot, error) {
	if maxAge < time.Second || maxAge > 24*time.Hour {
		maxAge = (model.BaselineConfig{}).MaxAge()
	}
	scope.MaxAgeSeconds = int(maxAge / time.Second)
	key, err := BaselineRequestKey(scope)
	if err != nil {
		return model.BaselineSnapshot{}, err
	}
	request := scope.Session.Entries[scope.ExchangeIndex].Request
	s := model.BaselineSnapshot{SchemaVersion: model.BaselineSchemaVersion, Source: "live_control", CampaignID: campaignID, RequestKey: key, TargetHash: baselineHash(scope.TargetURL), RecordingID: scope.Session.ID, Method: request.Method, Endpoint: endpoint.NewKey(request.Method, request.Path).Path, PrefixLength: scope.ExchangeIndex + 1, MeasuredAt: measuredAt.UTC(), ExpiresAt: measuredAt.UTC().Add(maxAge), Quality: "unavailable", Reasons: []string{"live_controls_unavailable"}}
	s.ContextHash = scope.policy().BaselineContextHash()
	if baseline == nil || len(baseline.Controls) < 3 {
		return s, s.Validate()
	}
	if baseline.TargetURL != scope.TargetURL || !reflect.DeepEqual(baseline.OriginalRequest, request) {
		s.Reasons = []string{"live_control_context_mismatch"}
		return s, s.Validate()
	}
	// Reuse the same bounded, control-only profile attached to finding details.
	profile := freshStatistics(baseline)
	if profile == nil {
		return s, s.Validate()
	}
	s.SampleCount = profile.samples
	s.StatisticsVersion = model.BaselineStatisticsVersion
	s.LatencyMs, s.ResponseSize = profile.latency, profile.size
	s.StatusDistribution = profile.statuses
	s.Quality, s.Reasons = "ready", nil
	s.Headers = map[string][]string{}
	bodyHashes := map[string]bool{}
	shapes := map[string]bool{}
	for _, result := range baseline.Controls {
		bodyHashes[baselineHash(string(result.RespBody))] = true
		for _, name := range []string{"Content-Type", "Strict-Transport-Security", "Content-Security-Policy", "X-Content-Type-Options", "X-Frame-Options", "Referrer-Policy", "Permissions-Policy", "Access-Control-Allow-Origin", "Access-Control-Allow-Credentials", "Server", "X-Powered-By", "X-AspNet-Version", "X-AspNetMvc-Version"} {
			value := headerValue(result.RespHeaders, name)
			if len(value) > 2048 {
				s.Quality = "limited"
				s.Reasons = appendUnique(s.Reasons, "header_value_limit")
			}
			value = boundedText(value, 2048)
			s.Headers[name] = appendUnique(s.Headers[name], value)
		}
		shape, ok := jsonShape(result.RespBody, scope.IgnoreJSONPaths)
		if ok {
			data, _ := json.Marshal(shape)
			if !shapes[string(data)] {
				shapes[string(data)] = true
				s.JSONShapes = append(s.JSONShapes, shape)
			}
		} else if strings.Contains(strings.ToLower(headerValue(result.RespHeaders, "Content-Type")), "json") {
			s.Quality = "limited"
			s.Reasons = appendUnique(s.Reasons, "json_shape_unavailable")
		}
	}
	for _, status := range profile.statuses {
		s.StatusCodes = append(s.StatusCodes, status.StatusCode)
	}
	for hash := range bodyHashes {
		s.BodySHA256 = append(s.BodySHA256, hash)
	}
	sort.Strings(s.BodySHA256)
	if len(s.StatusCodes) > 1 || len(s.JSONShapes) > 1 {
		s.Reasons = appendUnique(s.Reasons, "variable_response")
		if s.Quality == "ready" {
			s.Quality = "variable"
		}
	}
	for _, values := range s.Headers {
		if len(values) > 1 {
			s.Reasons = appendUnique(s.Reasons, "variable_headers")
			if s.Quality == "ready" {
				s.Quality = "variable"
			}
		}
	}
	for _, ex := range scope.Session.Entries[:scope.ExchangeIndex+1] {
		if ex.Request.BodyTruncated {
			s.Quality = "limited"
			s.Reasons = appendUnique(s.Reasons, "recorded_input_truncated")
		}
	}
	data, err := json.Marshal(s)
	if err != nil {
		return model.BaselineSnapshot{}, err
	}
	if len(data) > MaxBaselineSnapshotBytes {
		s.JSONShapes, s.Headers = nil, nil
		s.Quality = "limited"
		s.Reasons = appendUnique(s.Reasons, "snapshot_metadata_limit")
		// A large sample can exceed the budget with unique body digests alone.
		data, err = json.Marshal(s)
		if err != nil {
			return model.BaselineSnapshot{}, err
		}
		if len(data) > MaxBaselineSnapshotBytes {
			s.BodySHA256 = nil
		}
	}
	// Keep the numeric profile, but reject any remaining oversized identity data.
	data, err = json.Marshal(s)
	if err != nil {
		return model.BaselineSnapshot{}, err
	}
	if len(data) > MaxBaselineSnapshotBytes {
		return model.BaselineSnapshot{}, fmt.Errorf("baseline snapshot exceeds metadata limit")
	}
	return s, s.Validate()
}

func appendUnique(values []string, value string) []string {
	for _, old := range values {
		if old == value {
			return values
		}
	}
	return append(values, value)
}

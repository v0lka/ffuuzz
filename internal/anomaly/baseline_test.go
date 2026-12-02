package anomaly

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
)

func snapshotScope() BaselineScope {
	return BaselineScope{Session: model.RecordingSession{ID: "recording", Entries: []model.Exchange{{Request: model.RequestData{Method: "POST", Path: "/login", BodyB64: "credential-input"}}, {Request: model.RequestData{Method: "GET", Path: "/protected", Query: "user=1", Headers: map[string][]string{"Authorization": {"Bearer private-token"}, "Cookie": {"sid=private-cookie"}}}}}}, ExchangeIndex: 1, TargetURL: "https://target.test", TimeoutMs: 1000, ExtractionRules: []replayer.ExtractionRule{{Name: "token", Source: "header", Header: "X-Token", Regex: "(.*)"}}, IgnoreJSONPaths: []string{"/request_id"}}
}

func snapshotControls(scope BaselineScope) *BaselineEntry {
	var results []replayer.ExchangeResult
	for i, id := range []string{"one", "two", "six"} {
		results = append(results, replayer.ExchangeResult{StatusCode: 200, RequestSent: true, DurationMs: int64((i + 1) * 10), RespBody: []byte(`{"value":1,"request_id":"` + id + `"}`), RespHeaders: map[string][]string{"Content-Type": {"application/json"}, "Content-Security-Policy": {"default-src 'self'"}, "Set-Cookie": {"secret-cookie"}}})
	}
	return LiveBaseline(results, scope.Session.Entries[scope.ExchangeIndex].Request, scope.TargetURL)
}

func TestBaselineSnapshotMeasurementsAndPrivacy(t *testing.T) {
	scope := snapshotScope()
	live := snapshotControls(scope)
	before, _ := json.Marshal(live.Controls)
	now := time.Now().UTC()
	snapshot, err := BuildBaselineSnapshot("campaign", scope, live, now, time.Minute)
	if err != nil || snapshot.Quality != "ready" || snapshot.SampleCount != 3 || !snapshot.Current(now) || snapshot.Current(now.Add(time.Minute)) {
		t.Fatalf("invalid snapshot: %+v, %v", snapshot, err)
	}
	if snapshot.LatencyMs.P50 != 20 || snapshot.LatencyMs.Mean != 20 || math.Abs(snapshot.LatencyMs.StdDev-math.Sqrt(200.0/3)) > 0.00001 || snapshot.LatencyMs.Min != 10 || snapshot.LatencyMs.Max != 30 {
		t.Fatal("lost measured latency statistics", snapshot.LatencyMs)
	}
	// Tail values describe the three controls, not a high-confidence tail estimate.
	if snapshot.StatisticsVersion != model.BaselineStatisticsVersion || *snapshot.LatencyMs.P90 != 30 || *snapshot.LatencyMs.P99 != 30 || *snapshot.ResponseSize.P90 != snapshot.ResponseSize.Max || !reflect.DeepEqual(snapshot.StatusDistribution, []model.BaselineStatusFrequency{{StatusCode: 200, Count: 3}}) {
		t.Fatal("lost full statistical profile", snapshot)
	}
	if len(snapshot.JSONShapes) != 1 || snapshot.JSONShapes[0]["/value"] != "number" || snapshot.JSONShapes[0]["/request_id"] != "" || len(snapshot.BodySHA256) != 3 {
		t.Fatal("invalid structural or body metadata", snapshot)
	}
	data, _ := json.Marshal(snapshot)
	for _, secret := range []string{"private-token", "private-cookie", "credential-input", "secret-cookie", "Bearer", "Authorization", "request_id"} {
		if strings.Contains(string(data), secret) {
			t.Fatalf("snapshot persisted raw secret/input: %s", secret)
		}
	}
	after, _ := json.Marshal(live.Controls)
	if string(before) != string(after) {
		t.Fatal("snapshot changed detector controls")
	}
}

func TestBaselineIdentitySeparatesTargetAuthRequestAndPreparation(t *testing.T) {
	original := snapshotScope()
	key, err := BaselineRequestKey(original)
	if err != nil {
		t.Fatal(err)
	}
	changes := map[string]func(*BaselineScope){
		"max_age":            func(s *BaselineScope) { s.MaxAgeSeconds = 37 },
		"target":             func(s *BaselineScope) { s.TargetURL = "https://another.test" },
		"auth":               func(s *BaselineScope) { s.Session.Entries[1].Request.Headers["Authorization"] = []string{"other-user"} },
		"cookie":             func(s *BaselineScope) { s.Session.Entries[1].Request.Headers["Cookie"] = []string{"other-session"} },
		"query":              func(s *BaselineScope) { s.Session.Entries[1].Request.Query = "user=2" },
		"empty_query_marker": func(s *BaselineScope) { s.Session.Entries[1].Request.ForceQuery = true },
		"method":             func(s *BaselineScope) { s.Session.Entries[1].Request.Method = "POST" },
		"path":               func(s *BaselineScope) { s.Session.Entries[1].Request.Path = "/another" },
		"body":               func(s *BaselineScope) { s.Session.Entries[1].Request.BodyB64 = "other-body" },
		"prep":               func(s *BaselineScope) { s.Session.Entries[0].Request.BodyB64 = "other-identity" },
		"recording":          func(s *BaselineScope) { s.Session.ID = "other-recording" },
		"timeout":            func(s *BaselineScope) { s.TimeoutMs = 500 },
		"redirect":           func(s *BaselineScope) { s.StopRedirect = true },
		"rules":              func(s *BaselineScope) { s.ExtractionRules = nil },
		"ignore":             func(s *BaselineScope) { s.IgnoreJSONPaths = nil },
		"replay":             func(s *BaselineScope) { s.Session.Entries[1].ReplayState = &model.ReplayState{SuppressCookies: true} },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			scope := snapshotScope()
			change(&scope)
			changed, err := BaselineRequestKey(scope)
			if err != nil || changed == key {
				t.Fatalf("different context shared baseline: %s %v", changed, err)
			}
		})
	}
	original.Session.Entries = append(original.Session.Entries, model.Exchange{Request: model.RequestData{Path: "/unreached-later"}})
	same, _ := BaselineRequestKey(original)
	if same != key {
		t.Fatal("later exchanges changed preparation identity")
	}
}

func TestBaselineIdentityPreservesRawBytesAndRejectsWrongControls(t *testing.T) {
	scope := snapshotScope()
	scope.Session.Entries[1].Request.Headers["X-Raw"] = []string{string([]byte{0xff})}
	a, _ := BaselineRequestKey(scope)
	scope.Session.Entries[1].Request.Headers["X-Raw"] = []string{string([]byte{0xfe})}
	b, _ := BaselineRequestKey(scope)
	if a == b {
		t.Fatal("invalid UTF-8 inputs shared a fingerprint")
	}
	live := snapshotControls(scope)
	live.TargetURL = "https://another.test"
	snapshot, err := BuildBaselineSnapshot("campaign", scope, live, time.Now(), time.Minute)
	if err != nil || snapshot.Quality != "unavailable" || snapshot.Reasons[0] != "live_control_context_mismatch" {
		t.Fatal(snapshot, err)
	}
}

func TestBaselineSnapshotRejectsRecordedIncompleteAndFailedMeasurements(t *testing.T) {
	for _, kind := range []string{"recorded", "truncated", "cancelled", "5xx", "unsent", "negative_latency"} {
		t.Run(kind, func(t *testing.T) {
			scope := snapshotScope()
			baseline := snapshotControls(scope)
			switch kind {
			case "recorded":
				baseline = &BaselineEntry{P50Ms: 10, StatusCode: 200}
			case "truncated":
				baseline.Controls[0].BodyTruncated = true
			case "cancelled":
				baseline.Controls[0].ContextErr = context.Canceled
			case "5xx":
				baseline.Controls[0].StatusCode = 500
			case "unsent":
				baseline.Controls[0].RequestSent = false
			case "negative_latency":
				baseline.Controls[0].DurationMs = -1
			}
			snapshot, err := BuildBaselineSnapshot("campaign", scope, baseline, time.Now(), time.Minute)
			if err != nil || snapshot.Quality != "unavailable" || snapshot.SampleCount != 0 || snapshot.Current(time.Now()) || snapshot.LatencyMs != nil {
				t.Fatalf("invalid measurement accepted: %+v %v", snapshot, err)
			}
		})
	}
}

func TestBaselineVariableResponsesAndBoundedMetadata(t *testing.T) {
	scope := snapshotScope()
	live := snapshotControls(scope)
	live.Controls[1].StatusCode = 201
	live.Controls[1].RespBody = []byte(`{"new_key":true}`)
	snapshot, err := BuildBaselineSnapshot("campaign", scope, live, time.Now(), time.Minute)
	if err != nil || snapshot.Quality != "variable" || !reflect.DeepEqual(snapshot.StatusCodes, []int{200, 201}) || len(snapshot.JSONShapes) != 2 {
		t.Fatal("response variation hidden", snapshot, err)
	}
	if !reflect.DeepEqual(snapshot.StatusDistribution, []model.BaselineStatusFrequency{{StatusCode: 200, Count: 2}, {StatusCode: 201, Count: 1}}) {
		t.Fatal("variable controls lost their status frequencies", snapshot.StatusDistribution)
	}
	body := map[string]int{}
	for i := 0; i < 200; i++ {
		body[strings.Repeat("key", 500)+strings.Repeat("x", i)] = i
	}
	data, _ := json.Marshal(body)
	for i := range live.Controls {
		live.Controls[i].RespBody = data
	}
	snapshot, err = BuildBaselineSnapshot("campaign", scope, live, time.Now(), time.Minute)
	encoded, _ := json.Marshal(snapshot)
	if err != nil || len(encoded) > MaxBaselineSnapshotBytes || snapshot.Quality != "limited" || snapshot.Current(time.Now()) || snapshot.JSONShapes != nil || snapshot.LatencyMs == nil {
		t.Fatalf("oversized metadata not bounded: %d %+v %v", len(encoded), snapshot, err)
	}
}

// Larger samples retain statistics while optional hashes obey the JSON budget.
func TestBaselineStatisticsSampleAndMetadataLimits(t *testing.T) {
	scope := snapshotScope()
	live := snapshotControls(scope)
	live.Controls = make([]replayer.ExchangeResult, model.MaxBaselineSamples)
	for i := range live.Controls {
		live.Controls[i] = replayer.ExchangeResult{RequestSent: true, StatusCode: 200, DurationMs: int64(i), RespBody: []byte{byte(i / 256), byte(i % 256)}}
	}
	snapshot, err := BuildBaselineSnapshot("campaign", scope, live, time.Now(), time.Minute)
	if err != nil || snapshot.Quality != "limited" || snapshot.SampleCount != 1000 || snapshot.BodySHA256 != nil || *snapshot.LatencyMs.P90 != 899 || *snapshot.LatencyMs.P99 != 989 || snapshot.StatusDistribution[0].Count != 1000 {
		t.Fatal("large sample lost statistics or exceeded metadata policy", snapshot, err)
	}
	data, err := json.Marshal(snapshot)
	if err != nil || len(data) > MaxBaselineSnapshotBytes {
		t.Fatal(len(data), err)
	}
	live.Controls = append(live.Controls, live.Controls[0])
	snapshot, err = BuildBaselineSnapshot("campaign", scope, live, time.Now(), time.Minute)
	if err != nil || snapshot.Quality != "unavailable" || snapshot.SampleCount != 0 || snapshot.StatisticsVersion != 0 || snapshot.LatencyMs != nil {
		t.Fatal("unbounded control sample produced statistics", snapshot, err)
	}
}

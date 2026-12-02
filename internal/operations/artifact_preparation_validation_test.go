package operations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

func preparedValidationFixture() (model.ArtifactPayload, ArtifactVerification) {
	index := 0
	session := model.RecordingSession{SchemaVersion: 1, ID: "recording", Kind: model.RecordingScenario, Source: "json", EntryCount: 1,
		Entries: []model.Exchange{{Request: model.RequestData{Method: "POST", Path: "/probe", BodyB64: "AAEC"}, Response: model.ResponseData{Status: 200, BodyB64: "e30="}}}}
	expected := ArtifactVerification{FindingID: "11111111-1111-4111-8111-111111111111", ArtifactID: "22222222-2222-4222-8222-222222222222", CampaignID: "33333333-3333-4333-8333-333333333333", ArtifactRunID: "44444444-4444-4444-8444-444444444444", SchemaVersion: 2}
	return model.ArtifactPayload{SchemaVersion: 2, FindingID: expected.FindingID, CampaignID: expected.CampaignID, RunID: expected.ArtifactRunID,
		Target: model.TargetURL{BaseURL: "https://local.invalid/base"}, FailureCriterion: model.FailureCriterion{Type: model.FindingServerError, TimeoutMs: 1000, HTTPStatus: 500}, Session: session, MutationSeed: math.MaxInt64, MatchedExchangeIndex: &index}, expected
}

func preparedValidationJSON(t *testing.T, payload model.ArtifactPayload) []byte {
	t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func requireInvalidPreparedInput(t *testing.T, err error) {
	t.Helper()
	var failure *Error
	if !errors.As(err, &failure) || failure.Code != "INVALID_ARTIFACT_INPUT" || failure.Kind != KindUnprocessable || failure.Message != "artifact input is invalid or exceeds preparation limits" {
		t.Fatalf("expected fixed invalid-input error; got %v", err)
	}
}

func TestPreparedArtifactValidationPublishedPayload(t *testing.T) {
	payload, expected := preparedValidationFixture()
	control := payload.Session
	payload.ServerErrorControlSession = &control
	payload.ServerErrorExtractionRules = []model.ExtractionRule{{Name: "token", Source: "body", Regex: "(value)"}}
	payload.MutationTrace = &model.MutationTrace{Version: 1, Stage: "mutation", RequestIDs: []string{"original"}, ChangesByExchange: [][]model.MutationChange{{{Category: "body", Operator: "replace", Family: "boundary", Locator: "/value", OldValue: "1", NewValue: "2", Mode: "replace"}}}}
	data := preparedValidationJSON(t, payload)
	if !bytes.Contains(data, []byte(`"mutation_seed":"9223372036854775807"`)) {
		t.Fatal("fixture did not preserve exact int64 seed")
	}
	before := append([]byte(nil), data...)
	if err := validatePreparedArtifact(context.Background(), data, expected, model.FindingServerError); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, before) {
		t.Fatal("validation mutated source bytes")
	}
	// Request probes retain deliberately unusual wire values. Validation does
	// not normalize URI/header/body content or establish execution suitability.
	payload.Session.Entries[0].Request.Path = "/%zz\r\nprobe"
	payload.Session.Entries[0].Request.Headers = map[string][]string{"Deliberately Odd": {"\x00\r\n"}}
	payload.Session.Entries[0].Request.HTTP1Framing = "private-probe"
	if err := validatePreparedArtifact(context.Background(), preparedValidationJSON(t, payload), expected, model.FindingServerError); err != nil {
		t.Fatal(err)
	}
}

func TestPreparedArtifactValidationRequiredRootFields(t *testing.T) {
	payload, expected := preparedValidationFixture()
	var root map[string]json.RawMessage
	if err := json.Unmarshal(preparedValidationJSON(t, payload), &root); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"schema_version", "finding_id", "campaign_id", "run_id", "target", "failure_criterion", "session", "mutation_seed", "matched_exchange_index"} {
		for _, mode := range []string{"missing", "null", "case alias"} {
			t.Run(field+"/"+mode, func(t *testing.T) {
				next := make(map[string]json.RawMessage, len(root))
				for k, v := range root {
					next[k] = v
				}
				delete(next, field)
				switch mode {
				case "null":
					next[field] = json.RawMessage("null")
				case "case alias":
					next[strings.ToUpper(field)] = root[field]
				}
				data, err := json.Marshal(next)
				if err != nil {
					t.Fatal(err)
				}
				requireInvalidPreparedInput(t, validatePreparedArtifact(context.Background(), data, expected, model.FindingServerError))
			})
		}
	}
}

func TestPreparedArtifactValidationStrictJSON(t *testing.T) {
	payload, expected := preparedValidationFixture()
	data := string(preparedValidationJSON(t, payload))
	for name, change := range map[string]func(string) string{
		"unknown root": func(s string) string {
			return strings.Replace(s, `"schema_version":2`, `"unknown":"PRIVATE_VALUE","schema_version":2`, 1)
		},
		"unknown nested": func(s string) string {
			return strings.Replace(s, `"method":"POST"`, `"method":"POST","private_unknown":"PRIVATE_VALUE"`, 1)
		},
		"duplicate nested": func(s string) string {
			return strings.Replace(s, `"method":"POST"`, `"method":"GET","method":"POST"`, 1)
		},
		"escaped duplicate": func(s string) string {
			return strings.Replace(s, `"method":"POST"`, `"m\u0065thod":"GET","method":"POST"`, 1)
		},
		"case collision": func(s string) string {
			return strings.Replace(s, `"method":"POST"`, `"METHOD":"GET","method":"POST"`, 1)
		},
		"Unicode collision": func(s string) string {
			return strings.Replace(s, `"method":"POST"`, `"method":"POST","headers":{"S":["one"],"\u017f":["two"]}`, 1)
		},
		"trailing document": func(s string) string { return s + `{}` },
		"invalid UTF8":      func(s string) string { return strings.Replace(s, "/probe", "/probe\xff", 1) },
		"numeric seed": func(s string) string {
			return strings.Replace(s, `"mutation_seed":"9223372036854775807"`, `"mutation_seed":9223372036854775807`, 1)
		},
		"overflow seed":   func(s string) string { return strings.Replace(s, `"9223372036854775807"`, `"9223372036854775808"`, 1) },
		"fractional seed": func(s string) string { return strings.Replace(s, `"9223372036854775807"`, `"1.5"`, 1) },
		"typed field": func(s string) string {
			return strings.Replace(s, `"body_truncated":false`, `"body_truncated":"false"`, 1)
		},
		"unsupported schema": func(s string) string { return strings.Replace(s, `"schema_version":2`, `"schema_version":3`, 1) },
		"wrong finding":      func(s string) string { return strings.Replace(s, expected.FindingID, "PRIVATE_OTHER_FINDING", 1) },
		"wrong campaign":     func(s string) string { return strings.Replace(s, expected.CampaignID, "PRIVATE_OTHER_CAMPAIGN", 1) },
		"wrong run":          func(s string) string { return strings.Replace(s, expected.ArtifactRunID, "PRIVATE_OTHER_RUN", 1) },
	} {
		t.Run(name, func(t *testing.T) {
			requireInvalidPreparedInput(t, validatePreparedArtifact(context.Background(), []byte(change(data)), expected, model.FindingServerError))
		})
	}
	for _, seed := range []string{`"-9223372036854775808"`, `"0"`} {
		next := strings.Replace(data, `"9223372036854775807"`, seed, 1)
		if err := validatePreparedArtifact(context.Background(), []byte(next), expected, model.FindingServerError); err != nil {
			t.Fatalf("valid exact seed failed: %v", err)
		}
	}
}

func TestPreparedArtifactValidationSessionsAndBounds(t *testing.T) {
	for name, change := range map[string]func(*model.ArtifactPayload){
		"missing entries": func(p *model.ArtifactPayload) { p.Session.Entries = nil },
		"entry count":     func(p *model.ArtifactPayload) { p.Session.EntryCount = 2 },
		"negative count":  func(p *model.ArtifactPayload) { p.Session.EntryCount = -1 },
		"unknown kind":    func(p *model.ArtifactPayload) { p.Session.Kind = "private-unknown" },
		"unknown source":  func(p *model.ArtifactPayload) { p.Session.Source = "private-unknown" },
		"empty method":    func(p *model.ArtifactPayload) { p.Session.Entries[0].Request.Method = "" },
		"invalid method":  func(p *model.ArtifactPayload) { p.Session.Entries[0].Request.Method = "POST\r\nGET" },
		"empty path":      func(p *model.ArtifactPayload) { p.Session.Entries[0].Request.Path = "" },
		"truncated request": func(p *model.ArtifactPayload) {
			p.Session.Entries[0].Request.BodyTruncated = true
		},
		"bad request body":  func(p *model.ArtifactPayload) { p.Session.Entries[0].Request.BodyB64 = "PRIVATE_INVALID%%%" },
		"bad response body": func(p *model.ArtifactPayload) { p.Session.Entries[0].Response.BodyB64 = "PRIVATE_INVALID%%%" },
		"negative match": func(p *model.ArtifactPayload) {
			index := -1
			p.MatchedExchangeIndex = &index
		},
		"out of range match": func(p *model.ArtifactPayload) {
			index := 1
			p.MatchedExchangeIndex = &index
		},
		"empty supplied control": func(p *model.ArtifactPayload) { p.TimeoutControlSession = &model.RecordingSession{} },
		"invalid supplied control": func(p *model.ArtifactPayload) {
			control := p.Session
			control.Kind = "unknown"
			p.ServerErrorControlSession = &control
		},
		"session limit": func(p *model.ArtifactPayload) {
			p.Session = preparedSessionWithEntries(p.Session, maxPreparedSessionEntries+1)
		},
		"total limit": func(p *model.ArtifactPayload) {
			p.Session = preparedSessionWithEntries(p.Session, maxPreparedSessionEntries)
			control := p.Session
			p.TimeoutControlSession, p.ServerErrorControlSession, p.FormalControlSession = &control, &control, &control
			p.ML = &model.MLCriterion{Control: control}
		},
		"retained originals exceed total": func(p *model.ArtifactPayload) {
			large := preparedSessionWithEntries(p.Session, maxPreparedSessionEntries)
			p.Session = large
			p.FormalControlSession, p.TimeoutControlSession = &large, &large
			p.Minimization = &model.MinimizationRecord{OriginalSession: large, OriginalControlSession: large}
		},
		"wrong criterion": func(p *model.ArtifactPayload) { p.FailureCriterion.Type = model.FindingTimeout },
		"negative timeout": func(p *model.ArtifactPayload) {
			p.FailureCriterion.TimeoutMs = -1
		},
		"large timeout": func(p *model.ArtifactPayload) { p.FailureCriterion.TimeoutMs = 120001 },
		"invalid extraction": func(p *model.ArtifactPayload) {
			p.FormalExtractionRules = []model.ExtractionRule{{Name: "token", Source: "body", Regex: "["}}
		},
		"invalid ML extraction": func(p *model.ArtifactPayload) {
			p.ML = &model.MLCriterion{Control: p.Session, Rules: []model.ExtractionRule{{Name: "invalid name", Source: "body", Regex: "(x)"}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			payload, expected := preparedValidationFixture()
			change(&payload)
			requireInvalidPreparedInput(t, validatePreparedArtifact(context.Background(), preparedValidationJSON(t, payload), expected, model.FindingServerError))
		})
	}
	for _, timeout := range []int64{0, 1, 120000} {
		payload, expected := preparedValidationFixture()
		payload.FailureCriterion.TimeoutMs = timeout
		payload.Session.Kind, payload.Session.Source, payload.Session.EntryCount = "", "", 0
		payload.Session.Entries[0].Response.BodyTruncated = true
		if err := validatePreparedArtifact(context.Background(), preparedValidationJSON(t, payload), expected, model.FindingServerError); err != nil {
			t.Fatal(err)
		}
	}
	// Exercise the independent entry-count limits without the stricter JSON
	// node budget masking which admission bound rejected a large fixture.
	payload, _ := preparedValidationFixture()
	large := preparedSessionWithEntries(payload.Session, maxPreparedSessionEntries)
	total := maxPreparedTotalEntries - maxPreparedSessionEntries
	if err := validatePreparedSession(context.Background(), &large, &total); err != nil || total != maxPreparedTotalEntries {
		t.Fatalf("exact total entry bound rejected: total=%d error=%v", total, err)
	}
	requireInvalidPreparedInput(t, validatePreparedSession(context.Background(), &payload.Session, &total))
	total = 0
	tooLarge := preparedSessionWithEntries(payload.Session, maxPreparedSessionEntries+1)
	requireInvalidPreparedInput(t, validatePreparedSession(context.Background(), &tooLarge, &total))
}

func preparedSessionWithEntries(session model.RecordingSession, count int) model.RecordingSession {
	entry := session.Entries[0]
	session.Entries = make([]model.Exchange, count)
	for i := range session.Entries {
		session.Entries[i] = entry
	}
	session.EntryCount = count
	return session
}

func TestPreparedArtifactValidationSequenceAndMinimization(t *testing.T) {
	fixture := func() (model.ArtifactPayload, ArtifactVerification) {
		payload, expected := preparedValidationFixture()
		control := preparedSessionWithEntries(payload.Session, 3)
		payload.Session = preparedSessionWithEntries(payload.Session, 4)
		index := 3
		payload.MatchedExchangeIndex = &index
		payload.ServerErrorControlSession = &control
		payload.SequenceCriterion = &model.SequenceCriterion{Operator: "replay_cleanup", Producer: 0, Consumer: 2, ControlIndex: 2, Order: []int{0, 1, 2, 2}}
		payload.Minimization = &model.MinimizationRecord{OriginalSession: payload.Session, OriginalControlSession: control, OriginalMatchedExchangeIndex: 3, OriginalSequenceCriterion: payload.SequenceCriterion}
		return payload, expected
	}
	payload, expected := fixture()
	if err := validatePreparedArtifact(context.Background(), preparedValidationJSON(t, payload), expected, model.FindingServerError); err != nil {
		t.Fatalf("valid repeated/minimized mapping failed: %v", err)
	}
	// State exploration publishes the deliberate no-single-producer sentinel
	// in both the current criterion and the retained minimization original.
	exploration, expected := fixture()
	exploration.SequenceCriterion.Operator = "state_explore"
	exploration.SequenceCriterion.Producer = -1
	exploration.SequenceCriterion.StateTransition = &model.StateTransitionCriterion{Version: 1, From: "recorded-state", Action: 2}
	if err := validatePreparedArtifact(context.Background(), preparedValidationJSON(t, exploration), expected, model.FindingServerError); err != nil {
		t.Fatalf("published state exploration sentinel failed: %v", err)
	}
	for _, malformed := range []struct {
		name   string
		change func(*model.SequenceCriterion)
	}{
		{"missing transition", func(s *model.SequenceCriterion) { s.StateTransition = nil }},
		{"unknown transition version", func(s *model.SequenceCriterion) { s.StateTransition.Version = 2 }},
		{"missing source state", func(s *model.SequenceCriterion) { s.StateTransition.From = "" }},
		{"different transition action", func(s *model.SequenceCriterion) { s.StateTransition.Action = 1 }},
		{"different selected action", func(s *model.SequenceCriterion) { s.Consumer = 1; s.StateTransition.Action = 1 }},
		{"non sentinel producer", func(s *model.SequenceCriterion) { s.Producer = 0 }},
	} {
		t.Run("exploration/"+malformed.name, func(t *testing.T) {
			next, expected := fixture()
			next.SequenceCriterion.Operator, next.SequenceCriterion.Producer = "state_explore", -1
			next.SequenceCriterion.StateTransition = &model.StateTransitionCriterion{Version: 1, From: "recorded-state", Action: 2}
			malformed.change(next.SequenceCriterion)
			requireInvalidPreparedInput(t, validatePreparedArtifact(context.Background(), preparedValidationJSON(t, next), expected, model.FindingServerError))
		})
	}
	for name, change := range map[string]func(*model.ArtifactPayload){
		"missing exact control": func(p *model.ArtifactPayload) {
			p.FormalControlSession, p.ServerErrorControlSession = p.ServerErrorControlSession, nil
		},
		"invalid control index": func(p *model.ArtifactPayload) { p.SequenceCriterion.ControlIndex = 3 },
		"wrong selected control mapping": func(p *model.ArtifactPayload) {
			p.SequenceCriterion.ControlIndex = 1
		},
		"wrong original control mapping": func(p *model.ArtifactPayload) {
			original := *p.Minimization.OriginalSequenceCriterion
			original.ControlIndex = 1
			p.Minimization.OriginalSequenceCriterion = &original
		},
		"negative order": func(p *model.ArtifactPayload) { p.SequenceCriterion.Order[1] = -1 },
		"order exceeds control": func(p *model.ArtifactPayload) {
			p.SequenceCriterion.Order[1] = 3
		},
		"wrong order length": func(p *model.ArtifactPayload) { p.SequenceCriterion.Order = []int{0} },
		"producer exceeds control": func(p *model.ArtifactPayload) {
			p.SequenceCriterion.Producer = 3
		},
		"negative producer outside exploration": func(p *model.ArtifactPayload) {
			p.SequenceCriterion.Producer = -1
		},
		"unsupported negative exploration producer": func(p *model.ArtifactPayload) {
			p.SequenceCriterion.Operator, p.SequenceCriterion.Producer = "state_explore", -2
		},
		"missing retained originals": func(p *model.ArtifactPayload) { p.Minimization.OriginalControlSession = model.RecordingSession{} },
		"wrong original index":       func(p *model.ArtifactPayload) { p.Minimization.OriginalMatchedExchangeIndex = 4 },
		"original index exceeds control without sequence": func(p *model.ArtifactPayload) {
			p.Minimization.OriginalSequenceCriterion = nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			next, expected := fixture()
			change(&next)
			requireInvalidPreparedInput(t, validatePreparedArtifact(context.Background(), preparedValidationJSON(t, next), expected, model.FindingServerError))
		})
	}
	payload.Minimization = &model.MinimizationRecord{OriginalsOmitted: true}
	if err := validatePreparedArtifact(context.Background(), preparedValidationJSON(t, payload), expected, model.FindingServerError); err != nil {
		t.Fatalf("explicitly omitted originals failed: %v", err)
	}
}

func TestPreparedArtifactValidationBaseURL(t *testing.T) {
	for _, raw := range []string{"", "/relative", "ftp://local.invalid/", "http:///missing", "https://user:PRIVATE@local.invalid/", "https://local.invalid/?secret=PRIVATE", "https://local.invalid/?", "https://local.invalid/#PRIVATE", "https://local.invalid/#", "https:opaque", "https://local.invalid:bad/", "https://local.invalid:0/", "https://local.invalid:65536/", "https://local.invalid:999999/", "https://local.invalid:/"} {
		t.Run(raw, func(t *testing.T) {
			payload, expected := preparedValidationFixture()
			payload.Target.BaseURL = raw
			requireInvalidPreparedInput(t, validatePreparedArtifact(context.Background(), preparedValidationJSON(t, payload), expected, model.FindingServerError))
		})
	}
	for _, raw := range []string{"http://local.invalid/", "https://[::1]:8443/base", "HTTP://local.invalid/", "https://local.invalid:65535/"} {
		if !preparedBaseURL(raw) {
			t.Fatalf("valid absolute HTTP base URL rejected: %q", raw)
		}
	}
}

func TestPreparedArtifactJSONTraversalBounds(t *testing.T) {
	for _, tc := range []struct {
		name  string
		data  string
		valid bool
	}{
		{"at depth", strings.Repeat("[", maxPreparedArtifactDepth-1) + "0" + strings.Repeat("]", maxPreparedArtifactDepth-1), true},
		{"over depth", strings.Repeat("[", maxPreparedArtifactDepth) + "0" + strings.Repeat("]", maxPreparedArtifactDepth), false},
		{"at nodes", "[" + strings.Repeat("0,", maxPreparedArtifactNodes-2) + "0]", true},
		{"over nodes", "[" + strings.Repeat("0,", maxPreparedArtifactNodes-1) + "0]", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			walk := preparedJSONWalk{ctx: context.Background(), decoder: json.NewDecoder(strings.NewReader(tc.data)), root: make(map[string]bool)}
			_, err := walk.value(1)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v; error=%v", tc.valid, err)
			}
		})
	}
	payload, expected := preparedValidationFixture()
	requireInvalidPreparedInput(t, validatePreparedArtifact(context.Background(), make([]byte, maxArtifactVerificationBytes+1), expected, payload.FailureCriterion.Type))
}

func TestPreparedArtifactValidationCancellation(t *testing.T) {
	payload, expected := preparedValidationFixture()
	data := preparedValidationJSON(t, payload)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := validatePreparedArtifact(ctx, data, expected, model.FindingServerError); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation was lost: %v", err)
	}
	ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if err := validatePreparedArtifact(ctx, data, expected, model.FindingServerError); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline was lost: %v", err)
	}
	during := &preparedCancelDuringWalk{Context: context.Background(), remaining: 10}
	if err := validatePreparedArtifact(during, data, expected, model.FindingServerError); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation during token validation was lost: %v", err)
	}
}

type preparedCancelDuringWalk struct {
	context.Context
	remaining int
}

func (c *preparedCancelDuringWalk) Err() error {
	c.remaining--
	if c.remaining <= 0 {
		return context.Canceled
	}
	return nil
}

package anomaly

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

type inputTestTransport func(*http.Request) (*http.Response, error)

func (f inputTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func inputTestBaseline(original model.RequestData) *BaselineEntry {
	controls := make([]model.ExchangeResult, 3)
	for i := range controls {
		controls[i] = makeResult(200, 10, nil, []byte(fmt.Sprintf("control-%d", i)))
	}
	return LiveBaseline(controls, original, "http://target.test")
}

// Use real session preparation with an in-memory transport, including producer capture.
func replayInputCandidate(t *testing.T, candidate model.Exchange, produced string, respond func(*http.Request) (int, http.Header, string), variables ...map[string]string) model.ExchangeResult {
	t.Helper()
	producer := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/setup"}, ReplayState: &model.ReplayState{Step: "setup"}}
	rep := replayer.New(&http.Client{Transport: inputTestTransport(func(req *http.Request) (*http.Response, error) {
		status, headers, body := 200, http.Header{"Content-Type": {"application/json"}}, produced
		if req.URL.Path != "/setup" {
			status, headers, body = respond(req)
		}
		return &http.Response{StatusCode: status, Header: headers, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}, zerolog.Nop())
	var worker *replayer.WorkerContext
	if len(variables) > 0 {
		worker = replayer.NewWorkerContext(0, zerolog.Nop())
		worker.Client, worker.Variables = rep.DefaultClient, variables[0]
	}
	results, err := rep.ReplaySession(context.Background(), model.RecordingSession{Entries: []model.Exchange{producer, candidate}}, "http://target.test", worker, nil)
	t.Cleanup(func() { model.ReleaseExchangeResults(results) })
	if err != nil || len(results) != 2 || results[1].Err != nil || !results[1].RequestSent {
		t.Fatalf("stateful replay failed: %+v %v", results, err)
	}
	if results[1].RequestBeforeReplay == nil || !reflect.DeepEqual(*results[1].RequestBeforeReplay, candidate.Request) {
		t.Fatal("replay did not preserve the generated candidate")
	}
	return results[1]
}

func TestReflectionUsesMutationLocatorsBeforeStatefulRefresh(t *testing.T) {
	const recordedCSRF, freshCSRF, marker = "recorded-csrf-token", "fresh-csrf-token-891", "intentional-probe-729"
	for _, test := range []struct {
		name, mutation, response string
		want                     bool
	}{
		{"fresh_csrf", "header_probe", freshCSRF, false},
		{"unchanged_query_sibling", "header_probe", "unchanged-query", false},
		{"unchanged_json_sibling", "header_probe", "unchanged-json", false},
		{"fresh_path", "header_probe", "/items/fresh-item-452", false},
		{"mutated_bound_query", "query", marker, true},
		{"mutated_bound_header", "header", marker, true},
		{"mutated_bound_nested_json", "json", marker, true},
		{"fresh_nested_json_sibling", "json_sibling", freshCSRF, false},
		{"same_value_elsewhere", "same_value", marker, true},
		{"mutated_bound_form", "form", marker, true},
		{"overwritten_query_template", "query_template", freshCSRF, false},
		{"overwritten_header_template", "header_template", freshCSRF, false},
		{"overwritten_json_template", "json_template", freshCSRF, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			original := model.Exchange{Request: model.RequestData{
				Method: "POST", Path: "/items/recorded-item-123", Query: "csrf=" + recordedCSRF + "&q=unchanged-query",
				Headers: map[string][]string{"Content-Type": {"application/json"}, "X-CSRF-Token": {recordedCSRF}},
				BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"nested":{"csrf":"` + recordedCSRF + `","value":"unchanged-json"}}`)),
			}, ReplayState: &model.ReplayState{Step: "consumer"}}
			for _, target := range []model.ValueRef{{Location: "query", Key: "csrf"}, {Location: "header", Key: "X-CSRF-Token"}, {Location: "json", Key: "/nested/csrf"}} {
				binding := model.ValueBinding{ProducerStep: "setup", Source: model.ValueRef{Location: "json", Key: "/csrf"}, Target: target, RecordedValue: recordedCSRF}
				if target.Location == "json" {
					binding.TargetType = "string"
				}
				original.ReplayState.Bindings = append(original.ReplayState.Bindings, binding)
			}
			original.ReplayState.Bindings = append(original.ReplayState.Bindings, model.ValueBinding{ProducerStep: "setup", Source: model.ValueRef{Location: "json", Key: "/id"}, Target: model.ValueRef{Location: "path", Index: 2}, RecordedValue: "recorded-item-123"})
			if test.mutation == "same_value" {
				original.Request.Headers["X-Other"] = []string{marker}
			}
			if test.mutation == "form" {
				original.Request.Headers["Content-Type"] = []string{"application/x-www-form-urlencoded"}
				original.Request.BodyB64 = base64.StdEncoding.EncodeToString([]byte("csrf=" + recordedCSRF + "&q=unchanged-form"))
				binding := &original.ReplayState.Bindings[2]
				binding.Target, binding.TargetType = model.ValueRef{Location: "form", Key: "csrf"}, ""
			}
			candidate := model.CloneExchange(original)
			switch test.mutation {
			case "query", "same_value":
				candidate.Request.Query = "csrf=" + marker + "&q=unchanged-query"
			case "header":
				candidate.Request.Headers["X-CSRF-Token"][0] = marker
			case "json":
				candidate.Request.BodyB64 = base64.StdEncoding.EncodeToString([]byte(`{"nested":{"csrf":"` + marker + `","value":"unchanged-json"}}`))
			case "json_sibling":
				candidate.Request.BodyB64 = base64.StdEncoding.EncodeToString([]byte(`{"nested":{"csrf":"` + recordedCSRF + `","value":"` + marker + `"}}`))
			case "form":
				candidate.Request.BodyB64 = base64.StdEncoding.EncodeToString([]byte("csrf=" + marker + "&q=unchanged-form"))
			case "query_template":
				candidate.Request.Query = "csrf={{recorded}}&q=unchanged-query"
			case "header_template":
				candidate.Request.Headers["X-CSRF-Token"][0] = "{{recorded}}"
			case "json_template":
				candidate.Request.BodyB64 = base64.StdEncoding.EncodeToString([]byte(`{"nested":{"csrf":"{{recorded}}","value":"unchanged-json"}}`))
			default:
				candidate.Request.Headers["X-Probe"] = []string{marker}
			}
			result := replayInputCandidate(t, candidate, `{"csrf":"`+freshCSRF+`","id":"fresh-item-452"}`, func(req *http.Request) (int, http.Header, string) {
				if req.URL.Path != "/items/fresh-item-452" {
					t.Fatalf("path binding was not refreshed: %s", req.URL)
				}
				queryCSRF, headerCSRF, bodyCSRF := freshCSRF, freshCSRF, freshCSRF
				switch test.mutation {
				case "query", "same_value":
					queryCSRF = marker
				case "header":
					headerCSRF = marker
				case "json", "form":
					bodyCSRF = marker
				}
				if req.URL.Query().Get("csrf") != queryCSRF || req.Header.Get("X-CSRF-Token") != headerCSRF {
					t.Fatal("stateful replay overwrote a mutation or failed to refresh an unchanged field")
				}
				body, err := io.ReadAll(req.Body)
				if err != nil {
					t.Fatal(err)
				}
				if test.mutation == "form" {
					values, err := url.ParseQuery(string(body))
					if err != nil || values.Get("csrf") != bodyCSRF {
						t.Fatalf("unexpected form replay: %q %v", body, err)
					}
				} else {
					var document struct{ Nested struct{ CSRF string } }
					if err := json.Unmarshal(body, &document); err != nil || document.Nested.CSRF != bodyCSRF {
						t.Fatalf("unexpected JSON replay: %q %v", body, err)
					}
				}
				return 200, http.Header{"Content-Type": {"text/plain"}}, "prefix " + test.response + " suffix"
			}, map[string]string{"recorded": recordedCSRF})
			hits := (&ReflectionDetector{}).Detect(result.Exchange, result, inputTestBaseline(original.Request), model.AnomalyConfig{DetectReflections: true})
			if (len(hits) > 0) != test.want {
				t.Fatalf("mutation=%s response=%q: %+v", test.mutation, test.response, hits)
			}
			if test.want && (len(hits) != 1 || hits[0].Details.ReflectedInput != marker) {
				t.Fatalf("wrong reflected mutation: %+v", hits)
			}
		})
	}
}

func TestReflectionUsesActualValueOfMutatedTemplate(t *testing.T) {
	original := model.Exchange{Request: model.RequestData{Method: "GET", Path: "/target", Query: "q=recorded", Headers: map[string][]string{"X-CSRF-Token": {"{{csrf}}"}}}}
	candidate := model.CloneExchange(original)
	candidate.Request.Query = "q={{payload}}"
	const marker = "actual-template-probe"
	worker := replayer.NewWorkerContext(0, zerolog.Nop())
	worker.Variables = map[string]string{"payload": marker, "csrf": "fresh-template-csrf"}
	worker.Client = &http.Client{Transport: inputTestTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Query().Get("q") != marker || req.Header.Get("X-CSRF-Token") != "fresh-template-csrf" {
			t.Fatal("templates were not substituted")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(marker + " fresh-template-csrf")), Request: req}, nil
	})}
	result := replayer.New(worker.Client, zerolog.Nop()).ReplayExchange(context.Background(), candidate, "http://target.test", worker)
	defer result.Release()
	hits := (&ReflectionDetector{}).Detect(result.Exchange, result, inputTestBaseline(original.Request), model.AnomalyConfig{DetectReflections: true})
	if len(hits) != 1 || hits[0].Details.ReflectedInput != marker {
		t.Fatalf("actual mutation missing or unchanged template attributed: %+v", hits)
	}
}

func TestRedirectIgnoresStatefulURLRefreshAndKeepsMutatedBinding(t *testing.T) {
	for _, mutated := range []bool{false, true} {
		t.Run(fmt.Sprintf("mutated_%t", mutated), func(t *testing.T) {
			const recordedURL, freshURL, probeURL = "https://recorded.test/path", "https://fresh.test/path", "https://probe.test/path"
			original := model.Exchange{Request: model.RequestData{Method: "GET", Path: "/target", Query: "next=" + url.QueryEscape(recordedURL)}, ReplayState: &model.ReplayState{Step: "consumer", StopRedirect: true, Bindings: []model.ValueBinding{{ProducerStep: "setup", Source: model.ValueRef{Location: "json", Key: "/destination"}, Target: model.ValueRef{Location: "query", Key: "next"}, RecordedValue: recordedURL}}}}
			candidate := model.CloneExchange(original)
			candidate.Request.Headers = map[string][]string{"X-Probe": {"unrelated-payload"}}
			wantURL := freshURL
			if mutated {
				candidate.Request.Query = "next=" + url.QueryEscape(probeURL)
				wantURL = probeURL
			}
			result := replayInputCandidate(t, candidate, `{"destination":"`+freshURL+`"}`, func(req *http.Request) (int, http.Header, string) {
				if req.URL.Query().Get("next") != wantURL {
					t.Fatalf("unexpected replay destination: %s", req.URL)
				}
				return 302, http.Header{"Location": {req.URL.Query().Get("next")}}, ""
			})
			baseline := inputTestBaseline(original.Request)
			for i := range baseline.Controls {
				baseline.Controls[i].StatusCode = 302
				baseline.Controls[i].RespHeaders = http.Header{"Location": {fmt.Sprintf("https://control-%d.test/path", i)}}
			}
			hits := (&RedirectDetector{}).Detect(result.Exchange, result, baseline, model.AnomalyConfig{DetectRedirects: true})
			if (len(hits) == 1) != mutated || len(hits) > 1 || mutated && hits[0].Details.RedirectInput != probeURL {
				t.Fatalf("mutated=%t: %+v", mutated, hits)
			}
		})
	}
}

func TestInputLocatorsKeepRepeatedValuesAndEscapedJSONPointers(t *testing.T) {
	original := model.RequestData{Query: "q=same-value&q=old-value", Headers: map[string][]string{"X-Probe": {"same-value", "old-value"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"a/b":{"~key":["same-value","old-value"]}}`))}
	generated := model.CloneExchange(model.Exchange{Request: original}).Request
	generated.Query = "q=same-value&q=same-value"
	generated.Headers["X-Probe"][1] = "same-value"
	generated.BodyB64 = base64.StdEncoding.EncodeToString([]byte(`{"a/b":{"~key":["same-value","same-value"]}}`))
	if got := changedInputs(original, generated, &generated, nil); !reflect.DeepEqual(got, []string{"same-value", `{"a/b":{"~key":["same-value","same-value"]}}`}) {
		t.Fatalf("repeated occurrence lost its provenance: %q", got)
	}
	inputs := inputValues(generated)
	if !inputs.bodyComparable || !inputs.bounded || inputs.values[inputLocator{"json", "/a~1b/~0key/1", 0}] != "same-value" {
		t.Fatal("escaped nested locator missing")
	}
}

func TestInputLocatorsRejectAmbiguousOrUnboundedJSON(t *testing.T) {
	for _, raw := range []string{`{"x":"first","x":"second"}`, strings.Repeat("[", 65) + `"value"` + strings.Repeat("]", 65), `[` + strings.Repeat(`"value",`, 4096) + `"last"]`} {
		req := model.RequestData{BodyB64: base64.StdEncoding.EncodeToString([]byte(raw))}
		if !json.Valid([]byte(raw)) {
			t.Fatal("invalid test fixture")
		}
		if inputs := inputValues(req); inputs.bodyComparable {
			t.Fatal("ambiguous or over-budget JSON accepted")
		}
	}
	query := strings.Builder{}
	for i := range 5000 {
		fmt.Fprintf(&query, "q%d=value&", i)
	}
	inputs := inputValues(model.RequestData{Query: query.String()})
	if inputs.bounded || len(inputs.values) > 4097 {
		t.Fatal("input locator budget exceeded", len(inputs.values), inputs.bounded)
	}
}

func TestReflectionTreatsHeaderNamesCaseInsensitively(t *testing.T) {
	for _, mutated := range []bool{false, true} {
		original := model.RequestData{Method: "GET", Path: "/target", Headers: map[string][]string{"X-CSRF-Token": {"recorded-csrf-token"}}}
		generated := model.CloneExchange(model.Exchange{Request: original}).Request
		delete(generated.Headers, "X-CSRF-Token")
		generated.Headers["x-csrf-token"] = []string{"recorded-csrf-token"}
		actual := model.CloneExchange(model.Exchange{Request: generated}).Request
		actual.Headers["x-csrf-token"][0] = "fresh-csrf-token"
		if mutated {
			generated.Headers["x-csrf-token"][0] = "intentional-probe"
			actual.Headers["x-csrf-token"][0] = "intentional-probe"
		}
		result := makeResult(200, 10, nil, []byte(actual.Headers["x-csrf-token"][0]))
		result.RequestBeforeReplay = &generated
		hits := (&ReflectionDetector{}).Detect(model.Exchange{Request: actual}, result, inputTestBaseline(original), model.AnomalyConfig{DetectReflections: true})
		if (len(hits) == 1) != mutated || len(hits) > 1 {
			t.Fatalf("case-only header change lost provenance, mutated=%t: %+v", mutated, hits)
		}
	}
}

func TestAmbiguousJSONDoesNotHideOtherMutationSurfaces(t *testing.T) {
	const marker = "intentional-query-or-header-probe"
	const ambiguous = `{"token":"first-token","token":"second-token"}`
	const valid = `{"token":"other-json-value"}`
	for _, surface := range []string{"query", "header"} {
		for _, ambiguousAt := range []string{"original", "generated", "actual"} {
			t.Run(surface+"_"+ambiguousAt, func(t *testing.T) {
				original := model.RequestData{Method: "POST", Path: "/target", Query: "q=original", Headers: map[string][]string{"X-Probe": {"original"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(valid))}
				generated := model.CloneExchange(model.Exchange{Request: original}).Request
				if surface == "query" {
					generated.Query = "q=" + marker
				} else {
					generated.Headers["X-Probe"][0] = marker
				}
				actual := model.CloneExchange(model.Exchange{Request: generated}).Request
				requests := map[string]*model.RequestData{"original": &original, "generated": &generated, "actual": &actual}
				requests[ambiguousAt].BodyB64 = base64.StdEncoding.EncodeToString([]byte(ambiguous))
				result := makeResult(200, 10, nil, []byte(marker))
				result.RequestBeforeReplay = &generated
				detector := &ReflectionDetector{}
				baseline := inputTestBaseline(original)
				hits := detector.Detect(model.Exchange{Request: actual}, result, baseline, model.AnomalyConfig{DetectReflections: true})
				if len(hits) != 1 || hits[0].Details.ReflectedInput != marker {
					t.Fatalf("ambiguous JSON hid a %s mutation: %+v", surface, hits)
				}
				for _, body := range []string{valid, ambiguous, "other-json-value", "first-token", "second-token"} {
					result.RespBody = []byte(body)
					if hits := detector.Detect(model.Exchange{Request: actual}, result, baseline, model.AnomalyConfig{DetectReflections: true}); len(hits) != 0 {
						t.Fatalf("ambiguous JSON contributed mutation inputs: %+v", hits)
					}
				}
			})
		}
	}
}

func TestReflectionRejectsAnOverwrittenMutation(t *testing.T) {
	for _, surface := range []string{"query", "header", "json"} {
		t.Run(surface, func(t *testing.T) {
			request := func(value string) model.RequestData {
				req := model.RequestData{Method: "POST", Path: "/target"}
				switch surface {
				case "query":
					req.Query = "q=" + value
				case "header":
					req.Headers = map[string][]string{"X-Probe": {value}}
				case "json":
					req.BodyB64 = base64.StdEncoding.EncodeToString([]byte(`{"nested":{"value":"` + value + `"}}`))
				}
				return req
			}
			original, generated, actual := request("recorded-value"), request("intended-probe"), request("fresh-overwrite")
			result := makeResult(200, 10, nil, []byte("fresh-overwrite"))
			result.RequestBeforeReplay = &generated
			hits := (&ReflectionDetector{}).Detect(model.Exchange{Request: actual}, result, inputTestBaseline(original), model.AnomalyConfig{DetectReflections: true})
			if len(hits) != 0 {
				t.Fatalf("overwritten mutation attributed to actual value: %+v", hits)
			}
		})
	}
}

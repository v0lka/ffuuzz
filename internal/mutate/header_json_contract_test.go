package mutate

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"ffuuzz/internal/replayer"

	"ffuuzz/internal/model"
)

func TestHeaderContractAndTransport(t *testing.T) {
	received := make(chan http.Header, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Header.Clone()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	rep := replayer.New(server.Client(), zerolog.Nop())
	ex := protocolExchange("application/json", `{"unchanged":42}`)
	ex.Request.Headers["x-Custom"] = []string{"first", "second"}
	ex.Request.Headers["X-Other"] = []string{"stay"}
	ex.Request.Headers["Accept-Encoding"] = []string{"identity"}
	ex.Request.Headers["Content-Length"] = []string{"16"}
	for _, op := range allHeaderOps {
		t.Run(op, func(t *testing.T) {
			m := &HeaderMutator{MaxHdrLen: 256, EnabledOps: []string{op}}
			assertReproducible(t, m, ex)
			applied := 0
			for seed := int64(0); seed < 40; seed++ {
				result := m.Mutate(ex, newRNG(seed), 1)
				if op == "conflicting" {
					if result.Status != MutationSkipped || result.Reason != "malformed_headers_disabled" || len(result.Operators) != 0 || !reflect.DeepEqual(result.Exchange, ex) {
						t.Fatal("framing conflicts cannot be reported as applied with net/http")
					}
					continue
				}
				if result.Status != MutationApplied {
					if len(result.Operators) != 0 || !reflect.DeepEqual(result.Exchange, ex) {
						t.Fatal("unapplied header mutation changed input")
					}
					continue
				}
				applied++
				if len(result.Changes) != 1 || len(result.Operators) != 1 {
					t.Fatal("header operation must address one header")
				}
				change := result.Changes[0]
				key := strings.TrimPrefix(change.Locator, "/request/headers/")
				key = strings.ReplaceAll(strings.ReplaceAll(key, "~1", "/"), "~0", "~")
				before, _ := json.Marshal(ex.Request.Headers[key])
				after, _ := json.Marshal(result.Exchange.Request.Headers[key])
				if change.OldValue != string(before) || change.NewValue != string(after) || change.OldValue == change.NewValue {
					t.Fatal("header evidence does not describe the changed values")
				}
				for existing, values := range ex.Request.Headers {
					if existing != key && !reflect.DeepEqual(result.Exchange.Request.Headers[existing], values) {
						t.Fatal("unrelated header changed")
					}
				}
				if result.Exchange.Request.BodyB64 != ex.Request.BodyB64 {
					t.Fatal("header operation changed body")
				}
				wireResult := rep.ReplayExchange(context.Background(), result.Exchange, server.URL, nil)
				if wireResult.Err != nil {
					t.Fatal(wireResult.Err)
				}
				wire := <-received
				if !reflect.DeepEqual(wire.Values(key), result.Exchange.Request.Headers[key]) {
					t.Fatalf("%s header was normalized on the wire: %v", key, wire.Values(key))
				}
				for _, vals := range result.Exchange.Request.Headers {
					for _, value := range vals {
						if len(value) > 256 {
							t.Fatal("header budget exceeded")
						}
					}
				}
			}
			if op != "conflicting" && applied == 0 {
				t.Fatal("semantic header operator was never applied")
			}
		})
	}
}

func TestHeaderDictionaryCaseAndEndpointScope(t *testing.T) {
	dict := NewDictionary()
	dict.AddGlobal("x-custom", []string{"global", "\r\nInvalid: true", " trailing "})
	dict.AddForEndpoint("/users/{_}", "X-CUSTOM", []string{"scoped"})
	ex := makeEx("GET", "/users/123", "")
	ex.Request.Headers["x-Custom"] = []string{"original"}
	m := &HeaderMutator{UserDict: dict, EnabledOps: []string{"dict_substitute"}, MaxHdrLen: 256}
	assertReproducible(t, m, ex)
	seen := map[string]bool{}
	for seed := int64(0); seed < 800; seed++ {
		r := m.Mutate(ex, newRNG(seed), 1)
		for name, values := range r.Exchange.Request.Headers {
			if strings.EqualFold(name, "x-custom") {
				if name != "x-Custom" {
					t.Fatal("dictionary added a casing alias")
				}
				for _, value := range values {
					if !validHeaderValue(value) {
						t.Fatal("dictionary allowed rejected or normalized bytes")
					}
					seen[value] = true
				}
			}
		}
	}
	if !seen["global"] || !seen["scoped"] {
		t.Fatal("global or normalized endpoint dictionary was not used")
	}
}

// resolveRawPointer independently addresses a JSON value using RawMessage, so
// tests verify both pointer semantics and preservation of the original spelling.
func resolveRawPointer(t *testing.T, body []byte, pointer string) []byte {
	t.Helper()
	current := json.RawMessage(bytes.TrimSpace(body))
	if pointer == "" {
		return current
	}
	for _, segment := range strings.Split(strings.TrimPrefix(pointer, "/"), "/") {
		segment = strings.ReplaceAll(strings.ReplaceAll(segment, "~1", "/"), "~0", "~")
		if current[0] == '{' {
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(current, &obj); err != nil {
				t.Fatal(err)
			}
			current = obj[segment]
		} else {
			var arr []json.RawMessage
			if err := json.Unmarshal(current, &arr); err != nil {
				t.Fatal(err)
			}
			i, err := strconv.Atoi(segment)
			if err != nil || i < 0 || i >= len(arr) {
				t.Fatal("invalid array pointer")
			}
			current = arr[i]
		}
		if len(current) == 0 {
			t.Fatalf("pointer %s does not exist", pointer)
		}
	}
	return current
}

func TestJSONNestedContractAndBytePreservation(t *testing.T) {
	input := ` { "big":900719925474099312345, "a/b":{"~key":[{"name":"unique","n":17},[3,5]]}, "empty":[], "boolean":false } `
	ex := protocolExchange("Application/Problem+JSON; charset=utf-8", input)
	ex.Request.Headers["cOnTeNt-LeNgTh"] = []string{strconv.Itoa(len(input))}
	nested := false
	for _, op := range allJSONOps {
		t.Run(op, func(t *testing.T) {
			m := &JSONMutator{MaxBodyLen: 1 << 20, EnabledOps: []string{op}}
			assertReproducible(t, m, ex)
			for seed := int64(0); seed < 100; seed++ {
				r := m.Mutate(ex, newRNG(seed), 1)
				if r.Status != MutationApplied {
					if len(r.Operators) != 0 || !reflect.DeepEqual(r.Exchange, ex) {
						t.Fatal("unapplied JSON mutation changed input")
					}
					continue
				}
				body := protocolBody(t, r.Exchange)
				if !json.Valid(body) || len(r.Changes) != 1 || len(r.Operators) != 1 {
					t.Fatal("semantic JSON must have one address and valid bytes")
				}
				c := r.Changes[0]
				if c.Locator != "/request/body"+c.JSONPointer || c.Mode != "semantic" || len(c.ExpectedRules) == 0 || c.Family == "" {
					t.Fatal("missing JSON metadata")
				}
				if string(resolveRawPointer(t, []byte(input), c.JSONPointer)) != c.OldValue || string(resolveRawPointer(t, body, c.JSONPointer)) != c.NewValue {
					t.Fatal("JSON Pointer does not describe old/new value")
				}
				if bytes.Count([]byte(input), []byte(c.OldValue)) == 1 {
					expected := bytes.Replace([]byte(input), []byte(c.OldValue), []byte(c.NewValue), 1)
					if !bytes.Equal(body, expected) {
						t.Fatal("bytes outside the target value changed")
					}
				}
				if strings.HasPrefix(c.JSONPointer, "/a~1b/~0key/0/") {
					nested = true
				}
				if firstHeaderValue(r.Exchange.Request.Headers, "Content-Length") != "" {
					t.Fatal("stale content length survived body mutation")
				}
				if op == "type_substitute" {
					before, _ := decodeJSON([]byte(c.OldValue))
					after, _ := decodeJSON([]byte(c.NewValue))
					if jsonType(before) == jsonType(after) {
						t.Fatal("type_substitute kept the original type")
					}
				}
			}
		})
	}
	if !nested {
		t.Fatal("deeply nested escaped JSON Pointers were not reached")
	}
}

func TestJSONSemanticAndMalformedReachWire(t *testing.T) {
	received := make(chan []byte, 1)
	lengths := make(chan int64, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		received <- body
		lengths <- r.ContentLength
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	ex := protocolExchange("application/json", `{"wrapped":{"n":42,"str":"original"}}`)
	ex.Request.Headers["Content-Length"] = []string{"999"}
	rep := replayer.New(server.Client(), zerolog.Nop())
	ops := append(append([]string(nil), allJSONOps...), "invalid_number")
	for _, op := range ops {
		p := NewPipeline(model.MutationConfig{JSONBody: true, JSON: []string{op}, AllowMalformedJSON: op == "invalid_number"}, PipelineResources{})
		count := 0
		for seed := int64(0); seed < 15; seed++ {
			r := p.Mutate(ex, newRNG(seed), 1)
			if r.Status != MutationApplied {
				continue
			}
			count++
			out := protocolBody(t, r.Exchange)
			if op == "invalid_number" {
				if json.Valid(out) || r.Changes[0].Mode != "malformed" {
					t.Fatal("explicit invalid_number must produce malformed JSON")
				}
			} else if !json.Valid(out) {
				t.Fatal("semantic mode emitted invalid JSON")
			}
			res := rep.ReplayExchange(context.Background(), r.Exchange, server.URL, nil)
			if res.Err != nil {
				t.Fatal(res.Err)
			}
			if !bytes.Equal(<-received, out) || <-lengths != int64(len(out)) {
				t.Fatal("body or content length changed on the wire")
			}
		}
		// This fixture intentionally has no array target.
		if op != "array_mutation" && count == 0 {
			t.Fatalf("%s never reached transport", op)
		}
	}
	blocked := NewPipeline(model.MutationConfig{JSONBody: true, JSON: []string{"invalid_number"}}, PipelineResources{}).Mutate(ex, newRNG(1), 1)
	if blocked.Status != MutationSkipped || len(blocked.Operators) != 0 || !reflect.DeepEqual(blocked.Exchange, ex) {
		t.Fatal("malformed operator ran without explicit opt-in")
	}
}

func TestHeaderJSONSkipsErrorsAndBudgets(t *testing.T) {
	jsonEx := protocolExchange("application/json", `{"n":42}`)
	for _, m := range []ExchangeMutator{&JSONMutator{}, &HeaderMutator{}} {
		for _, intensity := range []float64{0, -1, math.NaN()} {
			r := m.Mutate(jsonEx, newRNG(1), intensity)
			if r.Status != MutationSkipped || len(r.Operators) != 0 || !reflect.DeepEqual(r.Exchange, jsonEx) {
				t.Fatal("disabled mutator changed input")
			}
		}
		if r := m.Mutate(jsonEx, nil, 1); r.Status != MutationSkipped {
			t.Fatal("nil RNG was not skipped")
		}
	}
	for _, cfg := range []model.MutationConfig{{Headers: true, Header: []string{"typo"}}, {JSONBody: true, JSON: []string{"typo"}}} {
		r := NewPipeline(cfg, PipelineResources{}).Mutate(jsonEx, newRNG(1), 1)
		if r.Status != MutationGenerationError || len(r.Operators) != 0 || !reflect.DeepEqual(r.Exchange, jsonEx) {
			t.Fatal("unknown operator silently enabled another mutation")
		}
	}
	fixtures := []struct{ body, reason string }{
		{`{"n":`, "invalid_json_input"},
		{`{"n":1,"n":2}`, "ambiguous_duplicate_json_keys"},
		{strings.Repeat("[", 130) + "0" + strings.Repeat("]", 130), "json_structure_budget_exceeded"},
	}
	for _, fixture := range fixtures {
		ex := protocolExchange("application/json", fixture.body)
		r := (&JSONMutator{}).Mutate(ex, newRNG(1), 1)
		if r.Status == MutationApplied || r.Reason != fixture.reason || !reflect.DeepEqual(r.Exchange, ex) {
			t.Fatalf("invalid/bounded input: %+v", r)
		}
	}
	for seed := int64(0); seed < 40; seed++ {
		ex := protocolExchange("application/json", `"x"`)
		cfg := model.MutationConfig{JSONBody: true, JSON: []string{"string_mutation"}, MaxBodyLen: 4}
		r := NewPipeline(cfg, PipelineResources{}).Mutate(ex, newRNG(seed), 1)
		if r.Status == MutationApplied {
			if b := protocolBody(t, r.Exchange); len(b) > 4 || !json.Valid(b) || r.Exchange.Request.BodyTruncated {
				t.Fatal("budget truncated semantic JSON")
			}
		} else if !reflect.DeepEqual(r.Exchange, ex) || len(r.Operators) != 0 {
			t.Fatal("over-budget mutation changed input")
		}
	}
}

func FuzzHeaderJSONMutationContract(f *testing.F) {
	f.Add(`{"nested":[{"x":"text","n":9007199254740993}]}`, "X-Custom", "value", int64(7), uint16(8192))
	f.Add(`null`, "x-test", "", int64(0), uint16(1))
	f.Add(`{"a/b":{"~key":[1,2]}}`, "Bad Header", "\r\n", int64(9), uint16(4096))
	f.Fuzz(func(t *testing.T, body, name, value string, seed int64, budget uint16) {
		if len(body) > 8192 || len(name) > 128 || len(value) > 8192 {
			return
		}
		ex := protocolExchange("application/json", body)
		ex.Request.Headers[name] = []string{value}
		before := cloneExchange(ex)
		limit := 1 + int(budget)%8192
		for _, m := range []ExchangeMutator{&JSONMutator{MaxBodyLen: limit}, &HeaderMutator{MaxHdrLen: limit}} {
			a := m.Mutate(ex, newRNG(seed), 1)
			b := m.Mutate(ex, newRNG(seed), 1)
			if !reflect.DeepEqual(a, b) || !reflect.DeepEqual(ex, before) {
				t.Fatal("determinism or corpus isolation failed")
			}
			if a.Status == MutationApplied {
				if len(a.Operators) != 1 || len(a.Changes) != 1 || a.Changes[0].OldValue == a.Changes[0].NewValue {
					t.Fatal("missing mutation evidence")
				}
				if a.Changes[0].Category == "json" {
					out, _ := base64.StdEncoding.DecodeString(a.Exchange.Request.BodyB64)
					if !json.Valid(out) || len(out) > limit {
						t.Fatal("invalid semantic JSON or exceeded budget")
					}
				}
			} else if len(a.Operators) != 0 || !reflect.DeepEqual(a.Exchange, ex) {
				t.Fatal("unapplied mutation changed input")
			}
		}
	})
}

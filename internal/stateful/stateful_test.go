package stateful

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

func jsonResponse(body string) model.ResponseData {
	return model.ResponseData{Status: 201, Headers: http.Header{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(body))}
}

func fixture() []model.Exchange {
	return []model.Exchange{
		{RequestID: "create", Request: model.RequestData{Method: "POST", Path: "/users"}, Response: jsonResponse(`{"id":42,"access_token":"recorded-token"}`)},
		{RequestID: "consume", Request: model.RequestData{Method: "POST", Path: "/users/42", Query: "keep=%2f&id=42&token=recorded-token", Headers: http.Header{"Authorization": {"Bearer recorded-token"}, "Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte("{ \"userId\" : 42, \"token\":\"recorded-token\", \"keep\":1.00 }"))}},
	}
}

// Exact scalar updates preserve unrelated wire formatting and numeric JSON types.
func TestPrepareAndRefresh(t *testing.T) {
	input := fixture()
	before, _ := json.Marshal(input)
	prepared, deps, err := Prepare(context.Background(), input, "recording")
	if err != nil || len(deps) != 6 {
		t.Fatalf("prepare: deps=%d err=%v", len(deps), err)
	}
	again, _, _ := Prepare(context.Background(), input, "recording")
	if !reflect.DeepEqual(prepared, again) {
		t.Fatal("identical recordings produced unstable binding identities")
	}
	runtime, err := NewRuntime(prepared)
	if err != nil {
		t.Fatal(err)
	}
	runtime.Capture(prepared[0].ReplayState.Step, jsonResponse(`{"id":1,"access_token":"fresh+/token"}`))
	if err := runtime.Apply(&prepared[1]); err != nil {
		t.Fatal(err)
	}
	b, _ := base64.StdEncoding.DecodeString(prepared[1].Request.BodyB64)
	if prepared[1].Request.Path != "/users/1" || prepared[1].Request.Query != "keep=%2f&id=1&token=fresh%2B%2Ftoken" || prepared[1].Request.Headers["Authorization"][0] != "Bearer fresh+/token" || string(b) != "{ \"userId\" : 1, \"token\":\"fresh+/token\", \"keep\":1.00 }" {
		t.Fatal("refresh changed formatting or lost a binding")
	}
	after, _ := json.Marshal(input)
	if string(before) != string(after) {
		t.Fatal("inference or replay modified the source recording")
	}
}

// Changed values, changed JSON types, duplicate keys, and malformed probes survive.
func TestRefreshPreservesIntentionalMutations(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"changed_value", `{"userId":999}`},
		{"changed_type", `{"userId":"42"}`},
		{"duplicate_key", `{"userId":42,"userId":42}`},
		{"malformed", `{"userId":42`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entries, _, _ := Prepare(context.Background(), fixture(), "x")
			ex := entries[1]
			ex.Request.Path = "/changed"
			ex.Request.Query = ""
			ex.Request.Headers["Authorization"] = []string{"Bearer changed"}
			ex.Request.BodyB64 = base64.StdEncoding.EncodeToString([]byte(tc.body))
			runtime, _ := NewRuntime(entries)
			// No producer is needed after all bound values have been intentionally changed.
			if err := runtime.Apply(&ex); err != nil {
				t.Fatal(err)
			}
			body, _ := base64.StdEncoding.DecodeString(ex.Request.BodyB64)
			if string(body) != tc.body || ex.Request.Headers["Authorization"][0] != "Bearer changed" {
				t.Fatal("automatic refresh undid the mutation")
			}
		})
	}
}

// Ambiguous producers, failed/truncated responses, and common values stay unlinked.
func TestInferenceRejectsWeakEvidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func([]model.Exchange) []model.Exchange
	}{
		{"ambiguous", func(e []model.Exchange) []model.Exchange { return []model.Exchange{e[0], e[0], e[1]} }},
		{"duplicate_json", func(e []model.Exchange) []model.Exchange { e[0].Response = jsonResponse(`{"id":42,"id":42}`); return e }},
		{"failure", func(e []model.Exchange) []model.Exchange { e[0].Response.Status = 500; return e }},
		{"truncated", func(e []model.Exchange) []model.Exchange { e[0].Response.BodyTruncated = true; return e }},
		{"get_echo", func(e []model.Exchange) []model.Exchange {
			e[0].Request.Method = "GET"
			e[0].Response = jsonResponse(`{"id":42}`)
			return e
		}},
		{"common", func(e []model.Exchange) []model.Exchange {
			e[0].Response = jsonResponse(`{"id":1,"token":"ok","other":"42"}`)
			return e
		}},
		{"oversized_json", func(e []model.Exchange) []model.Exchange {
			e[0].Response.BodyB64 = strings.Repeat("a", maxBody*2)
			return e
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, deps, err := Prepare(context.Background(), tc.edit(fixture()), "x")
			if err != nil || len(deps) != 0 {
				t.Fatalf("weak evidence created links: %d %v", len(deps), err)
			}
		})
	}
}

// Header/form bindings and RFC 6901 keys work without normalizing untouched bytes.
func TestHeaderFormAndPointerBindings(t *testing.T) {
	entries := []model.Exchange{
		{Request: model.RequestData{Method: "GET", Path: "/csrf"}, Response: model.ResponseData{Status: 200, Headers: http.Header{"X-CSRF-Token": {"recorded-csrf"}}}},
		{Request: model.RequestData{Method: "POST", Path: "/users"}, Response: jsonResponse(`{"a/b":{"~key":{"id":42}}}`)},
		{Request: model.RequestData{Method: "POST", Path: "/users", Headers: http.Header{"Content-Type": {"application/x-www-form-urlencoded"}, "X-CSRF-Token": {"recorded-csrf"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte("keep=%2f&user_id=42&csrf=recorded-csrf"))}},
	}
	prepared, deps, err := Prepare(context.Background(), entries, "x")
	if err != nil || len(deps) != 3 {
		t.Fatalf("links: %d %v", len(deps), err)
	}
	runtime, _ := NewRuntime(prepared)
	runtime.Capture(prepared[0].ReplayState.Step, model.ResponseData{Status: 200, Headers: http.Header{"X-CSRF-Token": {"fresh+csrf"}}})
	runtime.Capture(prepared[1].ReplayState.Step, jsonResponse(`{"a/b":{"~key":{"id":73}}}`))
	if err := runtime.Apply(&prepared[2]); err != nil {
		t.Fatal(err)
	}
	b, _ := base64.StdEncoding.DecodeString(prepared[2].Request.BodyB64)
	if string(b) != "keep=%2f&user_id=73&csrf=fresh%2Bcsrf" || prepared[2].Request.Headers["X-CSRF-Token"][0] != "fresh+csrf" {
		t.Fatal("form/header refresh lost exact encoding")
	}
}

// Repeated failures invalidate cached values, and independent runtimes never share them.
func TestProducerFailureAndIsolation(t *testing.T) {
	entries, _, _ := Prepare(context.Background(), fixture(), "x")
	runtime, _ := NewRuntime(entries)
	runtime.Capture(entries[0].ReplayState.Step, jsonResponse(`{"id":73,"access_token":"fresh-token"}`))
	runtime.Capture(entries[0].ReplayState.Step, model.ResponseData{Status: 500})
	if err := runtime.Apply(&entries[1]); !errors.Is(err, ErrUnresolved) {
		t.Fatalf("failed producer reused an old value: %v", err)
	}
	other, _ := NewRuntime(entries)
	if err := other.Apply(&entries[1]); !errors.Is(err, ErrUnresolved) {
		t.Fatal("runtime reused state from another replay")
	}
	different, _, _ := Prepare(context.Background(), fixture(), "other-recording")
	if different[0].ReplayState.Step == entries[0].ReplayState.Step {
		t.Fatal("recording identities collided")
	}
}

// Relative Location can supply an ID; authority changes and path traversal cannot.
func TestLocationAndPathSafety(t *testing.T) {
	for _, fresh := range []string{"/users/fresh%2Fid%3Fquery", "https://other.invalid/users/fresh", "/users/.."} {
		t.Run(fresh, func(t *testing.T) {
			entries := fixture()
			entries[0].Response = model.ResponseData{Status: 201, Headers: http.Header{"Location": {"/users/42"}}}
			entries[1].Request = model.RequestData{Method: "GET", Path: "/users/42"}
			prepared, deps, _ := Prepare(context.Background(), entries, "x")
			if len(deps) != 1 {
				t.Fatal("relative Location was not inferred")
			}
			runtime, _ := NewRuntime(prepared)
			runtime.Capture(prepared[0].ReplayState.Step, model.ResponseData{Status: 201, Headers: http.Header{"Location": {fresh}}})
			err := runtime.Apply(&prepared[1])
			if strings.HasPrefix(fresh, "/users/fresh") {
				if err != nil || prepared[1].Request.Path != "/users/fresh%2Fid%3Fquery" {
					t.Fatal("response data escaped its path segment", err)
				}
			} else if err == nil {
				t.Fatal("unsafe Location produced a replay path")
			}
		})
	}
}

func TestMetadataAndParsingBounds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := Prepare(ctx, fixture(), "x"); !errors.Is(err, context.Canceled) {
		t.Fatal("inference ignored cancellation")
	}
	if _, _, err := Prepare(context.Background(), make([]model.Exchange, MaxSteps+1), "x"); err == nil {
		t.Fatal("step budget ignored")
	}
	for _, body := range []string{`{"id":42,"id":73}`, `{"id":42} {}`, strings.Repeat("[", 34) + "42" + strings.Repeat("]", 34), "[" + strings.Repeat("42,", 1024) + "42]", "\xff"} {
		if _, err := jsonScalars([]byte(body)); err == nil {
			t.Fatal("invalid or unbounded JSON accepted")
		}
	}
	for _, ref := range []model.ValueRef{{Location: "header", Key: "Host"}, {Location: "header", Key: "Content-Length"}, {Location: "path", Index: 0}, {Location: "url"}} {
		entries, _, _ := Prepare(context.Background(), fixture(), "x")
		entries[1].ReplayState.Bindings[0].Target = ref
		if _, err := NewRuntime(entries); err == nil {
			t.Fatal("unsafe saved target accepted")
		}
	}
}

// Duplicate consumers and coincidental scalar equality are not inferred as dependencies.
func TestInferenceConsumerProvenance(t *testing.T) {
	entries := fixture()
	entries[1].Request = model.RequestData{Method: "POST", Path: "/users", Query: "id=42&id=42&limit=42", Headers: http.Header{"Authorization": {"Bearer recorded-token", "Bearer recorded-token"}, "Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"limit":42,"page":42,"other":"recorded-token"}`))}
	_, deps, err := Prepare(context.Background(), entries, "x")
	if err != nil || len(deps) != 0 {
		t.Fatal("duplicate or coincidental consumers were inferred")
	}
}

func TestInferenceBindingBudget(t *testing.T) {
	entries := fixture()
	var query strings.Builder
	for i := range MaxBindings + 1 {
		if i > 0 {
			query.WriteByte('&')
		}
		query.WriteString(strconv.Itoa(i) + "_id=42")
	}
	entries[1].Request = model.RequestData{Method: "GET", Path: "/users", Query: query.String()}
	if _, _, err := Prepare(context.Background(), entries, "x"); err == nil {
		t.Fatal("binding budget was silently truncated or ignored")
	}
	prepared, _, _ := Prepare(context.Background(), fixture(), "x")
	binding := prepared[1].ReplayState.Bindings[0]
	prepared[1].ReplayState.Bindings = make([]model.ValueBinding, MaxBindings+1)
	for i := range prepared[1].ReplayState.Bindings {
		b := binding
		b.Target = model.ValueRef{Location: "query", Key: strconv.Itoa(i) + "_id"}
		prepared[1].ReplayState.Bindings[i] = b
	}
	if _, err := NewRuntime(prepared); err == nil {
		t.Fatal("saved metadata bypassed the binding budget")
	}
}

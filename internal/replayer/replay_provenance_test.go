package replayer

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

func TestReplayKeepsOwnedRequestBeforeSubstitutions(t *testing.T) {
	minimum, maximum, minLength, maxLength := 1.0, 10.0, uint64(1), uint64(10)
	ex := model.Exchange{Request: model.RequestData{
		Method: "POST", Path: "/items/{{id}}", Query: "q={{id}}",
		Headers:     map[string][]string{"Content-Type": {"application/json"}, "X-CSRF-Token": {"{{csrf}}"}},
		BodyB64:     base64.StdEncoding.EncodeToString([]byte(`{"csrf":"{{csrf}}"}`)),
		SchemaHints: []model.ParameterHint{{Name: "q", Enum: []string{"recorded"}, Minimum: &minimum, Maximum: &maximum, MinLength: &minLength, MaxLength: &maxLength}},
	}}
	want := model.CloneExchange(ex).Request
	client := &http.Client{Transport: budgetTransport(func(req *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(req.Body)
		if err != nil || req.URL.Path != "/items/live-id" || req.URL.RawQuery != "q=live-id" || req.Header.Get("X-CSRF-Token") != "fresh-csrf" || string(body) != `{"csrf":"fresh-csrf"}` {
			t.Fatalf("substituted wire request: %s %v %q %v", req.URL, req.Header, body, err)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok")), Request: req}, nil
	})}
	rep := New(client, zerolog.Nop())
	completed := false
	rep.Traffic = &TrafficPolicy{Completed: func(result model.ExchangeResult) {
		completed = true
		if result.RequestBeforeReplay == nil || !reflect.DeepEqual(*result.RequestBeforeReplay, want) {
			t.Error("completion observer did not receive the generated request")
		}
	}}
	worker := NewWorkerContext(time.Second, zerolog.Nop())
	worker.Client = client
	worker.Variables = map[string]string{"id": "live-id", "csrf": "fresh-csrf"}
	result := rep.ReplayExchange(context.Background(), ex, "http://target.test", worker)
	defer result.Release()
	if result.Err != nil || !completed || !result.RequestSent || result.RequestBeforeReplay == nil {
		t.Fatalf("replay failed: %+v", result)
	}
	if !reflect.DeepEqual(*result.RequestBeforeReplay, want) || !reflect.DeepEqual(ex.Request, want) {
		t.Fatal("preparation modified the generated request or its snapshot")
	}
	if result.Exchange.Request.Path != "/items/live-id" || result.Exchange.Request.Headers["X-CSRF-Token"][0] != "fresh-csrf" {
		t.Fatal("exchange no longer describes the substituted request")
	}
	for _, public := range []any{result, result.Exchange} {
		encoded, err := json.Marshal(public)
		if err != nil || strings.Contains(string(encoded), "RequestBeforeReplay") || strings.Contains(string(encoded), "{{csrf}}") || strings.Contains(string(encoded), "{{id}}") {
			t.Fatalf("private candidate leaked into public JSON: %s %v", encoded, err)
		}
	}
	// Both the original and actual request may be retained and edited independently.
	ex.Request.Headers["X-CSRF-Token"][0] = "changed-original"
	ex.Request.SchemaHints[0].Enum[0] = "changed-original"
	result.Exchange.Request.Headers["X-CSRF-Token"][0] = "changed-actual"
	result.Exchange.Request.SchemaHints[0].Enum[0] = "changed-actual"
	if !reflect.DeepEqual(*result.RequestBeforeReplay, want) {
		t.Fatal("snapshot shares mutable fields with another request")
	}
	*ex.Request.SchemaHints[0].Minimum = 100
	*ex.Request.SchemaHints[0].MinLength = 100
	*result.Exchange.Request.SchemaHints[0].Maximum = 100
	*result.Exchange.Request.SchemaHints[0].MaxLength = 100
	hint := result.RequestBeforeReplay.SchemaHints[0]
	if *hint.Minimum != 1 || *hint.Maximum != 10 || *hint.MinLength != 1 || *hint.MaxLength != 10 {
		t.Fatal("snapshot shares scalar schema constraints with another request")
	}
}

func TestReplayKeepsOwnedRequestWhenPreparationFails(t *testing.T) {
	ex := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/{{id}}", BodyTruncated: true, Headers: map[string][]string{"X-Probe": {"original"}}}}
	want := model.CloneExchange(ex).Request
	worker := NewWorkerContext(time.Second, zerolog.Nop())
	worker.Variables["id"] = "live-id"
	rep := New(&http.Client{Transport: budgetTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid request reached the transport")
		return nil, nil
	})}, zerolog.Nop())
	result := rep.ReplayExchange(context.Background(), ex, "http://target.test", worker)
	if result.Err == nil || result.RequestSent || result.RequestBeforeReplay == nil || !reflect.DeepEqual(*result.RequestBeforeReplay, want) {
		t.Fatalf("failed preparation lost original candidate: %+v", result)
	}
	ex.Request.Headers["X-Probe"][0] = "changed"
	if !reflect.DeepEqual(*result.RequestBeforeReplay, want) {
		t.Fatal("failed preparation retained shared headers")
	}
}

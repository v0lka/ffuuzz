package main

import (
	"encoding/json"
	"reflect"
	"testing"

	"ffuuzz/internal/api"
	"ffuuzz/internal/operations"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestAutopilotCommandKeysAndReplayAreDocumented(t *testing.T) {
	raw, err := generate(contractRoot())
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	paths := document["paths"].(map[string]any)
	start := paths["/autopilot/tasks/{id}/start"].(map[string]any)["post"].(map[string]any)
	foundKey := false
	for _, raw := range start["parameters"].([]any) {
		parameter := raw.(map[string]any)
		if parameter["name"] == "Idempotency-Key" {
			foundKey = parameter["required"] == true && parameter["schema"].(map[string]any)["format"] == "uuid"
		}
	}
	if !foundKey {
		t.Fatal("autopilot command identity is not documented")
	}
	resume := paths["/autopilot/tasks/{id}/resume"].(map[string]any)["post"].(map[string]any)
	for _, raw := range resume["parameters"].([]any) {
		if raw.(map[string]any)["name"] == "Idempotency-Key" {
			t.Fatal("recovery acquired a second command key")
		}
	}
	if _, exists := resume["responses"].(map[string]any)["202"]; !exists {
		t.Fatal("recovery does not return an accepted Start receipt")
	}
	stream := paths["/autopilot/tasks/{id}/stream"].(map[string]any)["get"].(map[string]any)
	foundCursor := false
	for _, raw := range stream["parameters"].([]any) {
		parameter := raw.(map[string]any)
		if parameter["name"] == "Last-Event-ID" {
			foundCursor = parameter["in"] == "header"
		}
	}
	media := stream["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)["text/event-stream"].(map[string]any)
	if !foundCursor || media["x-event-id"] != "watermark" || !reflect.DeepEqual(media["x-event-types"], []any{"snapshot", "reset"}) {
		t.Fatal("cursor/reset contract is incomplete", media)
	}
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	for _, name := range []string{"State", "AttemptState", "PlanningMode", "WorkspaceExecutionState", "WorkspaceExecutionPhase"} {
		if len(schemas[name].(map[string]any)["enum"].([]any)) == 0 {
			t.Fatal("autopilot enum is not constrained", name)
		}
	}
	resumeFields := schemas["AutopilotResumeRequestRequestShape"].(map[string]any)["required"]
	if !reflect.DeepEqual(resumeFields, []any{"start_ref", "instance_id", "execution_revision", "expected_revision"}) {
		t.Fatal("recovery reference is not exact and required", resumeFields)
	}
	if got := schemas["PlanningMode"].(map[string]any)["enum"]; !reflect.DeepEqual(got, []any{"", "saved_analysis"}) {
		t.Fatal("planning mode does not retain its exact public values", got)
	}
}

// Deletion requires an exact origin; browsing keeps origin filters optional.
func TestQueryRequirednessIsRouteSpecific(t *testing.T) {
	raw, err := generate(contractRoot())
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name     string
				In       string
				Required bool
			}
		}
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path string
		required     map[string]bool
	}{
		{"delete", "/recordings/by-prefix", map[string]bool{"scheme": true, "host": true, "port": true, "path_prefix": false}},
		{"get", "/recordings", map[string]bool{"scheme": false, "host": false, "port": false, "path_prefix": false, "limit": false, "offset": false}},
		{"get", "/recordings/export", map[string]bool{"scheme": false, "host": false, "port": false, "path_prefix": false}},
		{"post", "/campaigns/{id}/stop", map[string]bool{"run_id": true}},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			actual := map[string]bool{}
			for _, parameter := range document.Paths[tc.path][tc.method].Parameters {
				if parameter.In == "query" {
					actual[parameter.Name] = parameter.Required
				}
			}
			for name, want := range tc.required {
				if got, exists := actual[name]; !exists || got != want {
					t.Errorf("query %s: present=%v required=%v, want required=%v", name, exists, got, want)
				}
			}
		})
	}
}

// The same field may be optional when decoded but always emitted in responses.
func TestInputSchemasPreserveOmissionAndRequiredBinding(t *testing.T) {
	raw, err := generate(contractRoot())
	if err != nil {
		t.Fatal(err)
	}
	var document any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource("https://ffuuzz.invalid/control-api", document); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		value any
		valid bool
	}{
		{"CampaignConfigRequestShape", map[string]any{}, true},
		{"ReproduceRequestRequestShape", map[string]any{}, true},
		{"CreateCampaignRequestRequestShape", map[string]any{}, false},
		{"CreateCampaignRequestRequestShape", map[string]any{"name": "x", "recording_ids": []any{}, "config": map[string]any{}}, true},
		{"CreateCampaignRequestRequestShape", map[string]any{"name": 17, "recording_ids": []any{}, "config": map[string]any{}}, false},
		{"AutopilotCreateRequestRequestShape", map[string]any{"goal": "Saved traffic", "backend_id": "local"}, true},
		{"AutopilotCreateRequestRequestShape", map[string]any{"planning_mode": ""}, true},
		{"AutopilotCreateRequestRequestShape", map[string]any{"planning_mode": "saved_analysis"}, true},
		{"AutopilotCreateRequestRequestShape", map[string]any{"planning_mode": nil}, false},
		{"AutopilotCreateRequestRequestShape", map[string]any{"planning_mode": "SAVED_ANALYSIS"}, false},
		{"AutopilotCreateRequestRequestShape", map[string]any{"planning_mode": "unrestricted"}, false},
		{"GRPCStopActionRequestShape", map[string]any{}, true},
		{"GRPCStopActionRequestShape", map[string]any{"request_key": ""}, true},
		{"GRPCStopActionRequestShape", map[string]any{"request_key": nil}, false},
		{"GRPCStopActionRequestShape", map[string]any{"request_key": 17}, false},
		{"GRPCStopAction", map[string]any{"id": "run"}, true},
		{"GRPCIDAction", map[string]any{"id": "finding"}, false},
		{"GRPCIDAction", map[string]any{"id": "finding", "request_key": "reproduce-key"}, true},
		{"GRPCRecordingAction", map[string]any{"id": "recording"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			compiled, err := compiler.Compile("https://ffuuzz.invalid/control-api#/components/schemas/" + tc.name)
			if err != nil {
				t.Fatal(err)
			}
			if got := compiled.Validate(tc.value); (got == nil) != tc.valid {
				t.Fatalf("valid=%v: %v", tc.valid, got)
			}
		})
	}
	// Every referenced schema must resolve, including responses absent in fixtures.
	defs := document.(map[string]any)["components"].(map[string]any)["schemas"].(map[string]any)
	for name := range defs {
		if _, err := compiler.Compile("https://ffuuzz.invalid/control-api#/components/schemas/" + name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Optional Stop keys must not change the request types of replay or reproduction.
func TestGRPCStopWireTypeIsIsolated(t *testing.T) {
	wanted := map[string]reflect.Type{
		"/grpc/campaigns/{id}/stop":     reflect.TypeFor[operations.GRPCStopAction](),
		"/grpc/findings/{id}/reproduce": reflect.TypeFor[operations.GRPCIDAction](),
		"/grpc/recordings/{id}/replay":  reflect.TypeFor[operations.GRPCRecordingAction](),
	}
	for _, route := range api.ControlWireContracts() {
		if expected, found := wanted[route.Path]; found {
			if route.Request != expected {
				t.Fatalf("%s: %v, want %v", route.Path, route.Request, expected)
			}
			delete(wanted, route.Path)
		}
	}
	if len(wanted) != 0 {
		t.Fatal("missing gRPC command contracts", wanted)
	}
}

type embeddedWire struct {
	Count int `json:"count"`
}

// Output generation is deterministic and fails instead of guessing ambiguous names.
func TestGenerationIsDeterministicAndRejectsNameCollisions(t *testing.T) {
	first, err := generate(contractRoot())
	if err != nil {
		t.Fatal(err)
	}
	second, err := generate(contractRoot())
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatal("wire schema generation is not deterministic")
	}
	g := &generator{definitions: map[string]any{}, names: map[reflect.Type]string{}, enums: map[string][]string{}}
	g.names[reflect.TypeFor[int]()] = "EmbeddedWire"
	defer func() {
		if recover() == nil {
			t.Error("colliding schema names were silently accepted")
		}
	}()
	g.describe(reflect.TypeFor[embeddedWire]())
}

// Stop reserves identity at Start and cannot depend on allocating a new key.
func TestCampaignStopUsesRunIdentity(t *testing.T) {
	raw, err := generate(contractRoot())
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name, In string
				Required bool
			}
		}
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"start", "stop"} {
		keyed := false
		for _, p := range doc.Paths["/campaigns/{id}/"+action]["post"].Parameters {
			if p.In == "header" && p.Name == "Idempotency-Key" && p.Required {
				keyed = true
			}
		}
		if keyed != (action == "start") {
			t.Fatalf("wrong key requirement for %s", action)
		}
	}
}

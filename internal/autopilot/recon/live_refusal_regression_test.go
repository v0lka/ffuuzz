package recon

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

// Only the synthetic schema, tool arguments and accepted reference are retained;
// the provider archive's messages, reasoning and authorization are absent.
//
//go:embed testdata/live_refusal_limit_100.json
var liveRefusalEvidence []byte

type liveRefusalCaller func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error)

func (f liveRefusalCaller) Call(ctx context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
	return f(ctx, request)
}

// The actual Recon refusal was a schema rejection of limit=100, rather than a
// view field or a wrong snapshot. The control changes that single value to 16
// and crosses the real native executor, authorization and immutable host reader.
func TestLiveReconRefusalLimit100StopsBeforeAuthorizationAndRead(t *testing.T) {
	var evidence struct {
		Schema              json.RawMessage `json:"schema"`
		Arguments           json.RawMessage `json:"arguments"`
		ExpectedSnapshotIDs []string        `json:"expected_snapshot_ids"`
	}
	if err := json.Unmarshal(liveRefusalEvidence, &evidence); err != nil {
		t.Fatal(err)
	}
	var actual pageRequest
	var fields map[string]json.RawMessage
	if json.Unmarshal(evidence.Arguments, &actual) != nil || json.Unmarshal(evidence.Arguments, &fields) != nil ||
		len(fields) != 3 || fields["view"] != nil || actual.Offset != 0 || actual.Limit != 100 ||
		len(evidence.ExpectedSnapshotIDs) != 1 || actual.SnapshotID != evidence.ExpectedSnapshotIDs[0] {
		t.Fatal("the minimal archived evidence no longer reproduces the actual call")
	}
	archived, _, err := roles.CompileToolSchema(evidence.Schema)
	archivedValue, parseErr := roles.ParseToolJSON(evidence.Arguments)
	if err != nil || parseErr != nil || archived.Validate(archivedValue) == nil {
		t.Fatal("the historical schema no longer demonstrates the original limit refusal")
	}
	// Historical model arguments and the trusted explicit host reader still
	// distinguish the original invalid limit from its one-field correction.
	historicalHost, historicalStore, historicalManifest, historicalInput, _ := reconFixture(t)
	historicalStore.snapshot.ID, historicalInput.Sources[0].ID = actual.SnapshotID, actual.SnapshotID
	historicalTools, err := historicalHost.Tools(context.Background(), historicalManifest.TaskID, historicalInput)
	if err != nil {
		t.Fatal(err)
	}
	beforeHistoricalRead := historicalStore.reads
	if _, err := historicalTools[0].Execute(context.Background(), evidence.Arguments); !errors.Is(err, contract.ErrInvalid) || historicalStore.reads != beforeHistoricalRead {
		t.Fatal("the historical explicit limit=100 was no longer independently rejected", err)
	}
	corrected := actual
	corrected.Limit = 16
	correctedValue, _ := roles.ParseToolJSON(fixtureJSON(t, corrected))
	if archived.Validate(correctedValue) != nil {
		t.Fatal("correcting only the original limit did not pass its historical schema")
	}
	if _, err := historicalTools[0].Execute(context.Background(), fixtureJSON(t, corrected)); err != nil || historicalStore.reads != beforeHistoricalRead+1 {
		t.Fatal("trusted explicit correct reference/limit no longer reads its bound input", err)
	}
	profiles, err := roles.LoadProfiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name       string
		limit      int
		identity   string
		wantSchema bool
		wantError  error
	}{
		{"current_bound_limit_100", 100, "snapshot", false, contract.ErrInvalid},
		{"current_bound_limit_16", 16, "snapshot", true, nil},
		{"task_id_is_not_snapshot", 16, "task", false, contract.ErrInvalid},
		{"recording_id_is_not_snapshot", 16, "recording", false, contract.ErrInvalid},
		{"operation_id_is_not_snapshot", 16, "operation", false, contract.ErrInvalid},
		{"exchange_id_is_not_snapshot", 16, "exchange", false, contract.ErrInvalid},
		{"constraints_id_is_not_snapshot", 16, "constraints", false, contract.ErrInvalid},
	} {
		t.Run(test.name, func(t *testing.T) {
			host, store, manifest, input, answer := reconFixture(t)
			store.snapshot.ID = actual.SnapshotID
			input.Sources[0].ID = actual.SnapshotID
			bound, err := host.Tools(context.Background(), manifest.TaskID, input)
			if err != nil {
				t.Fatal(err)
			}
			beforeReads := store.reads
			arguments := actual
			arguments.Limit = test.limit
			switch test.identity {
			case "task":
				arguments.SnapshotID = manifest.TaskID
			case "recording":
				arguments.SnapshotID = manifest.Recordings[0].ID
			case "operation":
				arguments.SnapshotID = manifest.Operations[0].ID
			case "exchange":
				arguments.SnapshotID = manifest.Exchanges[0].ID
			case "constraints":
				arguments.SnapshotID = manifest.ConstraintsRef
			}
			raw := fixtureJSON(t, arguments)
			if test.identity == "snapshot" {
				raw = fixtureJSON(t, map[string]int{"offset": arguments.Offset, "limit": arguments.Limit})
			}
			calls, authorizations := 0, 0
			request := roles.RunRequest{Profile: profiles["recon"], Input: fixtureJSON(t, roles.Input{
				SchemaVersion: 1, TaskID: manifest.TaskID, PlanVersion: 1, StepID: uuid.NewString(),
				RoleID: "recon", Objective: "Inspect the selected saved recording", ConstraintsRef: manifest.ConstraintsRef, Input: input,
			}), ModelIdentity: "openai/fixture-model", ContextTokens: 32768, OutputTokens: 2048, Tools: bound,
				Authorize: func(_ context.Context, name string) error {
					authorizations++
					if name != "inspect_inputs" {
						t.Errorf("unexpected authorization: %s", name)
					}
					return nil
				}}
			request.Caller = liveRefusalCaller(func(_ context.Context, call spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				if calls == 1 {
					advertised := false
					for _, descriptor := range call.Tools {
						if descriptor.Name != "inspect_inputs" {
							continue
						}
						advertised = true
						var archivedSchema, actualSchema map[string]any
						if json.Unmarshal(evidence.Schema, &archivedSchema) != nil || json.Unmarshal(descriptor.InputSchema, &actualSchema) != nil {
							t.Fatal("cannot compare the historical and current advertised contracts")
						}
						// Single-source model readers are now host-bound. The
						// historical explicit source field is not a model argument.
						delete(archivedSchema["properties"].(map[string]any), "snapshot_id")
						delete(actualSchema, "required")
						delete(archivedSchema, "required")
						for _, property := range actualSchema["properties"].(map[string]any) {
							field := property.(map[string]any)
							delete(field, "description")
							delete(field, "enum")
							delete(field, "default")
						}
						if !reflect.DeepEqual(archivedSchema, actualSchema) {
							t.Fatal("the finite guidance changed historical wire fields or limits")
						}
						schema, _, err := roles.CompileToolSchema(descriptor.InputSchema)
						value, parseErr := roles.ParseToolJSON(raw)
						if err != nil || parseErr != nil || (schema.Validate(value) == nil) != test.wantSchema {
							t.Fatal("wrong admission result for the actually advertised schema")
						}
						// Both the archived limit and a wrong identity now stop at
						// the advertised schema, before host storage/authorization.
						if schema.Validate(value) == nil && test.wantError == contract.ErrInvalid {
							t.Fatal("the archived invalid limit reached a host-owned check")
						}
					}
					if !advertised {
						t.Fatal("Recon inspect_inputs was not advertised")
					}
					return liveRefusalResponse("inspect_inputs", raw), nil
				}
				if calls > 2 {
					return nil, contract.ErrInvalid
				}
				last := call.Messages[len(call.Messages)-1]
				if last.Role != "tool" || !strings.Contains(last.Content, `"snapshot_id":"`+actual.SnapshotID+`"`) || !strings.Contains(last.Content, `"redacted":true`) {
					t.Fatal("the corrected request did not return the selected immutable inventory")
				}
				return liveRefusalResponse("finish", fixtureJSON(t, map[string]string{"answer": string(fixtureJSON(t, answer))})), nil
			})
			result, err := roles.Run(context.Background(), request)
			if test.wantError != nil {
				wantAuthorizations := 0
				if test.wantSchema {
					wantAuthorizations = 1
				}
				if result != nil || !errors.Is(err, roles.ErrRun) || !errors.Is(err, test.wantError) || calls != 1 || authorizations != wantAuthorizations || store.reads != beforeReads {
					t.Fatalf("failure crossed the wrong boundary: result=%v error=%v calls=%d authorizations=%d reads=%d before=%d", result, err, calls, authorizations, store.reads, beforeReads)
				}
				return
			}
			if err != nil || result == nil || calls != 2 || authorizations != 1 || store.reads != beforeReads+1 {
				t.Fatalf("correcting only the limit did not complete native Recon: result=%v error=%v calls=%d authorizations=%d reads=%d before=%d", result, err, calls, authorizations, store.reads, beforeReads)
			}
			if err := host.ValidateResult(context.Background(), manifest.TaskID, input, result); err != nil {
				t.Fatal("the successful control did not produce a host-grounded result", err)
			}
		})
	}
}

func liveRefusalResponse(name string, raw []byte) *spark.ChatResponse {
	return &spark.ChatResponse{Model: "fixture-model", StopReason: "tool_use", Message: spark.Message{Role: "assistant",
		ToolCalls: []spark.ToolCall{{ID: "live-refusal-fixture-call", Name: name, Input: raw}}}}
}

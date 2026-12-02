package recon

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

func TestReconReaderDefaultsUseOnlyTheSoleImmutableSnapshot(t *testing.T) {
	host, store, manifest, input, _ := reconFixture(t)
	// Dependency result identities never compete with the sole snapshot binding.
	input.Sources = append(input.Sources, roles.Source{Kind: "step_result", ID: uuid.NewString()})
	bound, err := host.Tools(context.Background(), manifest.TaskID, input)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range bound {
		schema, _, err := roles.CompileToolSchema(tool.InputSchema())
		if err != nil {
			t.Fatal(err)
		}
		for _, test := range []struct {
			raw           string
			offset, limit int
		}{
			{`{}`, 0, 16},
			{`{"offset":0}`, 0, 16},
			{`{"limit":16}`, 0, 16},
			{`{"offset":1,"limit":1}`, 1, 1},
		} {
			value, parseErr := roles.ParseToolJSON([]byte(test.raw))
			if parseErr != nil || schema.Validate(value) != nil {
				t.Fatal("documented omitted arguments failed the actual schema", tool.Name(), test.raw)
			}
			before := store.reads
			got, err := tool.Execute(context.Background(), []byte(test.raw))
			if err != nil || store.reads != before+1 {
				t.Fatal("defaulted read did not perform exactly one immutable snapshot read", tool.Name(), err)
			}
			want, err := tool.Execute(context.Background(), fixtureJSON(t, pageRequest{SnapshotID: store.snapshot.ID, Offset: test.offset, Limit: test.limit}))
			if err != nil || got.Content != want.Content || got.IsError {
				t.Fatal("omission changed the selected page rather than applying exact defaults", tool.Name(), err)
			}
		}
		// Trusted Planner adapters retain the explicit bound-reference reader
		// contract, while that parameter is absent from the child model schema.
		legacy := fixtureJSON(t, map[string]string{"snapshot_id": store.snapshot.ID})
		value, _ := roles.ParseToolJSON(legacy)
		if schema.Validate(value) == nil {
			t.Fatal("single-input model tool advertised a source-selection parameter")
		}
		if _, err := tool.Execute(context.Background(), legacy); err != nil {
			t.Fatal("the trusted Planner's explicit correct snapshot binding broke", err)
		}
		for _, raw := range []string{`{"snapshot_id":null}`, `{"snapshot_id":""}`, `{"offset":null}`, `{"limit":null}`, `{"limit":0}`, `{"limit":100}`, `{"offset":-1}`, `{"offset":513}`, `{"limit":"16"}`, `{"limit":16,"limit":1}`, `{"view":"inventory"}`, `{"url":"http://outside.test"}`} {
			value, parseErr := roles.ParseToolJSON([]byte(raw))
			if parseErr == nil && schema.Validate(value) == nil {
				t.Fatal("the default-capable schema admitted an explicitly invalid value", raw)
			}
			before := store.reads
			if _, err := tool.Execute(context.Background(), []byte(raw)); !errors.Is(err, contract.ErrInvalid) || store.reads != before {
				t.Fatal("explicit invalid arguments were defaulted or reached storage", tool.Name(), raw, err)
			}
		}
		before := store.reads
		if _, err := tool.Execute(context.Background(), fixtureJSON(t, map[string]string{"snapshot_id": uuid.NewString()})); !errors.Is(err, contract.ErrPermission) || store.reads != before {
			t.Fatal("an explicit foreign snapshot was silently replaced by the sole input", err)
		}
	}
}

func TestReconReaderMultipleSnapshotsRequireExplicitIdentityButDefaultPage(t *testing.T) {
	_, single, manifest, input, _ := reconFixture(t)
	other := single.snapshot
	other.ID = uuid.NewString()
	store := finiteSnapshotStore{single.snapshot.ID: single.snapshot, other.ID: other}
	input.Sources = append(input.Sources, roles.Source{Kind: "snapshot", ID: other.ID})
	host, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := host.Tools(context.Background(), manifest.TaskID, input)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range bound {
		schema, _, err := roles.CompileToolSchema(tool.InputSchema())
		if err != nil {
			t.Fatal(err)
		}
		for _, raw := range []string{`{}`, `{"offset":0,"limit":16}`} {
			value, _ := roles.ParseToolJSON([]byte(raw))
			if schema.Validate(value) == nil {
				t.Fatal("multi-input schema invented an implicit snapshot choice")
			}
			if _, err := tool.Execute(context.Background(), []byte(raw)); !errors.Is(err, contract.ErrInvalid) {
				t.Fatal("multi-input host invented an implicit snapshot choice", err)
			}
		}
		for _, id := range []string{single.snapshot.ID, other.ID} {
			raw := fixtureJSON(t, map[string]string{"snapshot_id": id})
			value, _ := roles.ParseToolJSON(raw)
			if schema.Validate(value) != nil {
				t.Fatal("explicit selected identity with omitted page arguments was denied")
			}
			got, err := tool.Execute(context.Background(), raw)
			want, wantErr := tool.Execute(context.Background(), fixtureJSON(t, pageRequest{SnapshotID: id, Offset: 0, Limit: 16}))
			if err != nil || wantErr != nil || got.Content != want.Content {
				t.Fatal("multi-input explicit identity did not preserve exact page defaults", err, wantErr)
			}
		}
	}
}

func TestReconNativeInventoryThenEmptyEndpointArgumentsUsesDocumentedFirstPage(t *testing.T) {
	host, store, manifest, input, answer := reconFixture(t)
	bound, err := host.Tools(context.Background(), manifest.TaskID, input)
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := roles.LoadProfiles()
	if err != nil {
		t.Fatal(err)
	}
	before := store.reads
	immutable := bytes.Clone(store.snapshot.Content)
	calls, authorizations := 0, 0
	result, err := roles.Run(context.Background(), roles.RunRequest{Profile: profiles["recon"], Input: fixtureJSON(t, roles.Input{SchemaVersion: 1, TaskID: manifest.TaskID, PlanVersion: 1, StepID: uuid.NewString(), RoleID: "recon", Objective: "Read the supplied saved metadata", ConstraintsRef: manifest.ConstraintsRef, Input: input}), ModelIdentity: "openai/fixture-model", ContextTokens: 32768, OutputTokens: 2048, Tools: bound,
		Authorize: func(context.Context, string) error { authorizations++; return nil },
		Caller: liveRefusalCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
			calls++
			switch calls {
			case 1:
				return liveRefusalResponse("inspect_inputs", []byte(`{"offset":0,"limit":16}`)), nil
			case 2:
				return liveRefusalResponse("get_endpoint_tree", []byte(`{}`)), nil
			default:
				last := request.Messages[len(request.Messages)-1]
				// Native history isolates the tool output as untrusted content.
				if last.Role != "tool" || !strings.Contains(last.Content, manifest.Operations[0].ID) || !strings.Contains(last.Content, store.snapshot.ID) {
					return nil, errors.New("the empty endpoint call did not return its inventory")
				}
				return liveRefusalResponse("finish", fixtureJSON(t, map[string]string{"answer": string(fixtureJSON(t, answer))})), nil
			}
		})})
	if err != nil || result == nil || calls != 3 || authorizations != 2 || store.reads != before+2 {
		t.Fatal("documented empty first-page request failed native schema/host execution", err, calls, authorizations, store.reads-before)
	}
	if err := host.ValidateResult(context.Background(), manifest.TaskID, input, result); err != nil {
		t.Fatal("defaulted immutable reads bypassed factual result validation", err)
	}
	if !bytes.Equal(immutable, store.snapshot.Content) {
		t.Fatal("immutable source was altered")
	}
}

func TestReconSingleBoundNativeReaderRejectsEverySourceParameterBeforeAuthorization(t *testing.T) {
	for _, kind := range []string{"correct_snapshot", "foreign_uuid", "unsupported_string", "null"} {
		t.Run(kind, func(t *testing.T) {
			host, store, manifest, input, _ := reconFixture(t)
			bound, err := host.Tools(context.Background(), manifest.TaskID, input)
			if err != nil {
				t.Fatal(err)
			}
			profiles, err := roles.LoadProfiles()
			if err != nil {
				t.Fatal(err)
			}
			var value any = store.snapshot.ID
			switch kind {
			case "foreign_uuid":
				value = uuid.NewString()
			case "unsupported_string":
				value = "unsupported-source"
			case "null":
				value = nil
			}
			before := store.reads
			calls, authorizations := 0, 0
			result, err := roles.Run(context.Background(), roles.RunRequest{Profile: profiles["recon"], Input: fixtureJSON(t, roles.Input{SchemaVersion: 1, TaskID: manifest.TaskID, PlanVersion: 1, StepID: uuid.NewString(), RoleID: "recon", Objective: "Read only the bound immutable source", ConstraintsRef: manifest.ConstraintsRef, Input: input}), ModelIdentity: "openai/fixture-model", ContextTokens: 32768, OutputTokens: 2048, Tools: bound,
				Authorize: func(context.Context, string) error { authorizations++; return nil },
				Caller: liveRefusalCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
					calls++
					return liveRefusalResponse("get_endpoint_tree", fixtureJSON(t, map[string]any{"snapshot_id": value})), nil
				})})
			if result != nil || !errors.Is(err, contract.ErrInvalid) || calls != 1 || authorizations != 0 || store.reads != before {
				t.Fatal("an unsupported source parameter was ignored, replaced or reached host authorization", err, calls, authorizations, store.reads-before)
			}
		})
	}
}

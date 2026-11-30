package cli

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/autopilot/recon"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

func fuzzerSelectionFixture(t *testing.T, kind model.RecordingKind) (fuzzerInventory, []string, []string) {
	t.Helper()
	task, inventoryID, constraints, recording := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	exchanges, operations := []string{uuid.NewString(), uuid.NewString(), uuid.NewString()}, []string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	session := model.RecordingSession{ID: recording, Kind: kind, Target: model.TargetInfo{Scheme: "http", Host: "fixture.test", Port: 80}, EntryCount: 3, Entries: []model.Exchange{
		{RequestID: "repeated-arbitrary-id", Request: model.RequestData{Method: "GET", Path: "/users/PRIVATE_SETUP"}},
		{RequestID: "repeated-arbitrary-id", Request: model.RequestData{Method: "GET", Path: "/users/PRIVATE_TARGET"}},
		{RequestID: "repeated-arbitrary-id", Request: model.RequestData{Method: "GET", Path: "/users/PRIVATE_AFTER"}},
	}}
	raw, err := json.Marshal(session)
	if err != nil {
		t.Fatal(err)
	}
	manifest := &recon.Manifest{SchemaVersion: 1, TaskID: task, ConstraintsRef: constraints, Recordings: []recon.Recording{{ID: recording, Kind: string(kind), EntryCount: 3, SelectedCount: 3, Complete: true}}, Operations: []recon.Operation{}, Exchanges: []recon.Exchange{}, Gaps: []recon.Gap{}}
	for i, id := range exchanges {
		manifest.Operations = append(manifest.Operations, recon.Operation{ID: operations[i], Origin: session.Target.Origin(), Method: "GET", Path: "/[segment]/[segment]", ExchangeRefs: []string{id}, Usable: true})
		manifest.Exchanges = append(manifest.Exchanges, recon.Exchange{ID: id, RecordingID: recording, OperationID: operations[i], Sequence: i, Status: 200, InScope: true})
	}
	input := &contract.ExecutionInput{SchemaVersion: 1, TaskID: task, InventoryID: inventoryID, ConstraintsRef: constraints, Recordings: []contract.ExecutionRecording{{ID: recording, Kind: string(kind), Session: raw, ExchangeIDs: exchanges, ExchangeSequences: []int{0, 1, 2}}}}
	return fuzzerInventory{manifest: manifest, input: input}, exchanges, operations
}

func TestFuzzerSelectionPreservesScenarioPrefixAndIndependentTargetPositions(t *testing.T) {
	for _, kind := range []model.RecordingKind{model.RecordingIndependent, model.RecordingScenario} {
		t.Run(string(kind), func(t *testing.T) {
			inventory, exchanges, operations := fuzzerSelectionFixture(t, kind)
			targets, setup, sessions, mask, origin, err := fuzzerSelection([]fuzzerInventory{inventory}, []string{operations[1]})
			if err != nil || !reflect.DeepEqual(targets, exchanges[1:2]) || len(sessions) != 1 || len(mask) != 1 || mask[0].RecordingID != sessions[0].ID || mask[0].ExchangeIndex != 1 || origin != (model.TargetInfo{Scheme: "http", Host: "fixture.test", Port: 80}).Origin() {
				t.Fatal("exact input selection lost identity/order", targets, setup, sessions, mask, origin, err)
			}
			if kind == model.RecordingScenario {
				if !reflect.DeepEqual(setup, exchanges[:1]) || len(sessions[0].Entries) != 2 || sessions[0].EntryCount != 2 || sessions[0].Entries[1].Request.Path != "/users/PRIVATE_TARGET" {
					t.Fatal("scenario included unrelated suffix or lost setup", setup, sessions)
				}
			} else if len(setup) != 0 || len(sessions[0].Entries) != 3 {
				t.Fatal("independent neighbors became setup or target positions changed before engine splitting", setup, sessions)
			}
		})
	}
}

func TestFuzzerSelectionRejectsUnknownOperationsMismatchedFactsAndScope(t *testing.T) {
	for _, scenario := range []string{"unknown_operation", "unusable_operation", "wrong_origin", "missing_exchange", "changed_sequence", "outside_setup"} {
		t.Run(scenario, func(t *testing.T) {
			inventory, _, operations := fuzzerSelectionFixture(t, model.RecordingScenario)
			refs := []string{operations[1]}
			switch scenario {
			case "unknown_operation":
				refs[0] = uuid.NewString()
			case "unusable_operation":
				inventory.manifest.Operations[1].Usable = false
			case "wrong_origin":
				inventory.manifest.Operations[1].Origin = "https://other.fixture.invalid"
			case "missing_exchange":
				inventory.manifest.Exchanges = inventory.manifest.Exchanges[1:]
			case "changed_sequence":
				inventory.manifest.Exchanges[0].Sequence = 10
			case "outside_setup":
				inventory.manifest.Exchanges[0].InScope = false
			}
			if _, _, _, _, _, err := fuzzerSelection([]fuzzerInventory{inventory}, refs); err == nil {
				t.Fatal("invalid source selection accepted", scenario)
			}
		})
	}
}

func TestFuzzerAuthorizationChecksActualHeadersAndSkipsIndependentNeighbors(t *testing.T) {
	inventory, _, operations := fuzzerSelectionFixture(t, model.RecordingIndependent)
	_, _, sessions, mask, _, err := fuzzerSelection([]fuzzerInventory{inventory}, operations[1:2])
	if err != nil {
		t.Fatal(err)
	}
	sessions[0].Entries[0].Request.Headers = map[string][]string{"Authorization": {"PRIVATE_NEIGHBOR_AUTH"}}
	scope := reconScope(t)
	if err := authorizeFuzzerSessions(sessions, mask, scope, scope, nil); err != nil {
		t.Fatal("unselected independent neighbor became a credential requirement", err)
	}
	sessions[0].Entries[1].Request.Headers = map[string][]string{"Authorization": {"PRIVATE_SELECTED_AUTH"}}
	if err := authorizeFuzzerSessions(sessions, mask, scope, scope, nil); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("selected request authorization header was not checked", err)
	}
	sessions[0].Entries[1].Request.Headers = map[string][]string{"Host": {"other.fixture.invalid"}}
	if err := authorizeFuzzerSessions(sessions, mask, scope, scope, nil); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("captured Host override was accepted", err)
	}
}

func selectedFuzzerFixture(t *testing.T) (*autopilot.TaskService, *executionImportStore, *executionImportReader, autopilot.RoleBinding, *recon.Manifest) {
	t.Helper()
	service, store, reader, task, constraints := executionImportFixture(t)
	ref, err := autopilotImportInputs(context.Background(), service, reader, task, constraints, []string{reader.value.Recordings[0].ID}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := service.GetSnapshot(context.Background(), task, ref)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := recon.ParseManifest(snapshot.Content)
	if err != nil {
		t.Fatal(err)
	}
	store.view.Document.Task.InputRefs = []string{ref}
	binding := autopilot.RoleBinding{TaskID: task, RoleID: "fuzzer", Input: roles.Input{TaskID: task, ConstraintsRef: constraints, Input: roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: ref}}}}}
	return service, store, reader, binding, manifest
}

func TestFuzzerInventoriesRejectMissingExpiredOrCorruptPrivateSource(t *testing.T) {
	for _, scenario := range []string{"missing", "expired", "unavailable", "wrong_kind", "changed_bytes", "wrong_digest", "unselected_inventory", "private_as_inventory"} {
		t.Run(scenario, func(t *testing.T) {
			service, store, reader, binding, manifest := selectedFuzzerFixture(t)
			private := store.snapshots[manifest.ExecutionRef]
			switch scenario {
			case "missing":
				delete(store.snapshots, manifest.ExecutionRef)
			case "expired":
				private.ExpiresAt = time.Now().Add(-time.Second)
				store.snapshots[manifest.ExecutionRef] = private
			case "unavailable":
				private.Available = false
				store.snapshots[manifest.ExecutionRef] = private
			case "wrong_kind":
				private.Kind = "report"
				store.snapshots[manifest.ExecutionRef] = private
			case "changed_bytes":
				private.Content = append(private.Content, ' ')
				store.snapshots[manifest.ExecutionRef] = private
			case "wrong_digest":
				manifest.ExecutionSHA256 = strings.Repeat("b", 64)
				public := store.snapshots[binding.Input.Input.Sources[0].ID]
				public.Content, _ = json.Marshal(manifest)
				public.SHA256 = fuzzerSHA(public.Content)
				store.snapshots[public.ID] = public
			case "unselected_inventory":
				store.view.Document.Task.InputRefs = nil
			case "private_as_inventory":
				binding.Input.Input.Sources[0].ID = manifest.ExecutionRef
			}
			if _, _, err := selectedFuzzerInventories(context.Background(), service, binding); err == nil {
				t.Fatal("invalid private source became executable", scenario)
			}
			if reader.executionCalls != 1 || reader.calls != 0 {
				t.Fatal("missing/corrupt source caused mutable recording reload", reader.executionCalls, reader.calls)
			}
		})
	}
}

func TestFuzzerMixedSourcesDoNotExpandReconSubsetThroughAnotherDirectInventory(t *testing.T) {
	service, store, _, binding, _ := selectedFuzzerFixture(t)
	recording, first, second := uuid.NewString(), uuid.NewString(), uuid.NewString()
	entries := []model.Exchange{
		{RequestID: "same", Request: model.RequestData{Method: "GET", Path: "/users/PRIVATE_FIRST"}, Response: model.ResponseData{Status: 200}},
		{RequestID: "same", Request: model.RequestData{Method: "GET", Path: "/users/PRIVATE_SECOND"}, Response: model.ResponseData{Status: 200}},
	}
	shas := []string{}
	for _, entry := range entries {
		raw, _ := json.Marshal(entry)
		shas = append(shas, fuzzerSHA(raw))
	}
	session, _ := json.Marshal(model.RecordingSession{ID: recording, Kind: model.RecordingIndependent, Target: model.TargetInfo{Scheme: "http", Host: "fixture.test", Port: 80}, EntryCount: 2, Entries: entries})
	reader := &executionImportReader{reconMetadataFixture: reconMetadataFixture{value: contract.ReconMetadata{Recordings: []contract.ReconRecording{{ID: recording, Kind: "independent", Scheme: "http", Host: "fixture.test", Port: 80, EntryCount: 2}}, Exchanges: []contract.ReconExchange{{ID: first, RecordingID: recording, Sequence: 0, Method: "GET", Path: entries[0].Request.Path, Status: 200}, {ID: second, RecordingID: recording, Sequence: 1, Method: "GET", Path: entries[1].Request.Path, Status: 200}}}}, recordings: []contract.ExecutionRecording{{ID: recording, Kind: "independent", Session: session, ExchangeIDs: []string{first, second}, ExchangeSequences: []int{0, 1}, ExchangeSHA256: shas}}}
	ref, err := autopilotImportInputs(context.Background(), service, reader, binding.TaskID, binding.Input.ConstraintsRef, []string{recording}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	public, err := service.GetSnapshot(context.Background(), binding.TaskID, ref)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := recon.ParseManifest(public.Content)
	if err != nil || len(manifest.Operations) != 2 {
		t.Fatal(manifest, err)
	}
	store.view.Document.Task.InputRefs = append(store.view.Document.Task.InputRefs, ref)
	step, delegation := uuid.NewString(), uuid.NewString()
	reconInput := roles.Input{SchemaVersion: 1, TaskID: binding.TaskID, PlanVersion: 1, StepID: step, RoleID: "recon", Objective: "Inspect second selected inventory", ConstraintsRef: binding.Input.ConstraintsRef, Input: roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: ref}}}}
	rawInput, _ := json.Marshal(reconInput)
	rawData, _ := json.Marshal(roles.ReconData{OperationRefs: []string{manifest.Operations[0].ID}, ExchangeRefs: []string{manifest.Operations[0].ExchangeRefs[0]}, SetupDependencies: []roles.SetupDependency{}, Coverage: roles.Coverage{UsableOperationRefs: []string{manifest.Operations[0].ID}, MissingInputs: []string{}}})
	store.view.Document.Steps = map[string]contract.Step{step: {ID: step, Role: "recon"}}
	store.view.Document.Delegations = map[string]contract.Delegation{delegation: {ID: delegation, StepID: step, Status: "completed", Execution: &contract.DelegationExecution{RoleID: "recon", Input: rawInput}, Result: &contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Subset selected", Data: rawData, Limitations: []string{}, Questions: []string{}}}}
	binding.Input.Input.Sources = append(binding.Input.Input.Sources, roles.Source{Kind: "step_result", ID: delegation})
	inventories, allowed, err := selectedFuzzerInventories(context.Background(), service, binding)
	if err != nil || len(inventories) != 2 || !allowed[manifest.Operations[0].ID] || allowed[manifest.Operations[1].ID] {
		t.Fatal("a direct inventory expanded unrelated Recon source permissions", allowed, err)
	}
}

func fuzzerCredentialScope(t *testing.T) *policy.Policy {
	t.Helper()
	raw := `{"schema_version":1,"targets":[{"origin":"http://fixture.test","allow_paths":["/users"],"exclude_paths":[],"methods":["GET"]}],"credentials":[{"ref":"fixture-credential","destinations":["http://fixture.test"],"headers":["authorization"]}],"tools":{"recon":["inspect_inputs","get_endpoint_tree"],"fuzzer":["get_mutation_catalog","validate_campaign_draft","create_campaign","start_campaign","get_campaign_status","get_campaign_run","wait_campaign_run","list_findings","stop_campaign"]},"redirects":"none"}`
	scope, err := policy.Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return scope
}

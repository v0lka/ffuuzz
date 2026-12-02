package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

func autopilotRoleExecution(t *testing.T, taskID, stepID, role, snapshotID string) *contract.DelegationExecution {
	t.Helper()
	input, err := json.Marshal(map[string]any{
		"schema_version": 1, "task_id": taskID, "plan_version": 1, "step_id": stepID,
		"role_id": role, "objective": "Inspect selected fixtures", "constraints_ref": uuid.NewString(),
		"input": map[string]any{"sources": []map[string]string{{"kind": "snapshot", "id": snapshotID}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Byte identity must survive JSONB's normalization of surrounding documents.
	// This deliberate spacing differs from the ordinary compacted encoder output.
	input = bytes.Replace(input, []byte(`"schema_version":1`), []byte(`"schema_version" : 1`), 1)
	input = append(append([]byte(" \n"), input...), '\n')
	sum := sha256.Sum256(input)
	return &contract.DelegationExecution{ClaimID: uuid.NewString(), RoleID: role,
		ProfileSHA256: strings.Repeat("a", 64), InputSHA256: hex.EncodeToString(sum[:]), Input: input,
		BackendID: "local", ModelIdentity: "openai/fixture-model"}
}

func TestLiveAutopilotRoleRecoveryPreservesProvenanceAndOwnedCleanup(t *testing.T) {
	for _, scope := range []string{"owned work", "other role work", "no work"} {
		t.Run(scope, func(t *testing.T) {
			_, store, first := autopilotFixture(t)
			ctx := context.Background()
			snapshot := autopilotTestSnapshot(first.Document.Task.ID, `{"selected":"immutable fixture"}`, time.Now().Add(time.Hour))
			snapshot.Kind = "input"
			if err := store.PutSnapshot(ctx, snapshot, first.Document.Task.Epoch); err != nil {
				t.Fatal(err)
			}
			accepted := autopilotNextWrite(t, first.Document, "role_accepted")
			accepted.Document.Task.State = contract.Running
			stepID, delegationID := uuid.NewString(), uuid.NewString()
			execution := autopilotRoleExecution(t, first.Document.Task.ID, stepID, "fuzzer", snapshot.ID)
			accepted.Document.Steps[stepID] = contract.Step{ID: stepID, Role: "fuzzer", Status: "running", Input: json.RawMessage(`{}`)}
			accepted.Document.Delegations[delegationID] = contract.Delegation{ID: delegationID, StepID: stepID, PlanVersion: 1,
				Epoch: first.Document.Task.Epoch, Status: "running", Execution: execution}
			// A previous immutable result is not reclassified by another child's recovery.
			historyStepID, historyID := uuid.NewString(), uuid.NewString()
			history := contract.Delegation{ID: historyID, StepID: historyStepID, PlanVersion: 1, Epoch: first.Document.Task.Epoch,
				Status: "partial", Execution: autopilotRoleExecution(t, first.Document.Task.ID, historyStepID, "recon", snapshot.ID),
				Result: &contract.RoleResult{SchemaVersion: 1, Outcome: "partial", Summary: "Selected fixtures are incomplete.",
					Data: json.RawMessage(`{}`), Limitations: []string{"The fixture lacks a response."}, Questions: []string{}}}
			accepted.Document.Steps[historyStepID] = contract.Step{ID: historyStepID, Role: "recon", Status: "partial", Input: json.RawMessage(`{}`)}
			accepted.Document.Delegations[historyID] = history
			actionID, resourceID, requestKey := uuid.NewString(), uuid.NewString(), uuid.NewString()
			if scope != "no work" {
				ownerStep := stepID
				if scope == "other role work" {
					ownerStep = historyStepID
				}
				accepted.Document.Actions[actionID] = contract.Action{ID: actionID, StepID: ownerStep, Kind: "campaign_start", RequestKey: requestKey, Status: "accepted"}
				accepted.Document.Resources[resourceID] = contract.Resource{ID: resourceID, ActionID: actionID, Kind: "run", ResourceID: uuid.NewString(), RunID: uuid.NewString(), Status: "active"}
			}
			if _, err := store.Save(ctx, accepted); err != nil {
				t.Fatal(err)
			}
			epoch := uuid.NewString()
			if err := store.Recover(ctx, epoch); err != nil {
				t.Fatal(err)
			}
			view, err := store.Get(ctx, first.Document.Task.ID)
			if err != nil {
				t.Fatal(err)
			}
			doc := view.Document
			delegation := doc.Delegations[delegationID]
			sum := sha256.Sum256(delegation.Execution.Input)
			if doc.Task.State != contract.Interrupted || doc.Task.Epoch != epoch || delegation.Status != "interrupted" ||
				delegation.Epoch != first.Document.Task.Epoch || !reflect.DeepEqual(delegation.Execution, execution) || delegation.Result != nil ||
				hex.EncodeToString(sum[:]) != delegation.Execution.InputSHA256 ||
				delegation.Failure == nil || delegation.Failure.Code != "INTERRUPTED" || delegation.Failure.Message != "Role execution was interrupted" || delegation.Failure.Retryable ||
				delegation.CleanupPending != (scope == "owned work") {
				t.Fatalf("recovery lost exact execution identity or safe factual state: %#v", delegation)
			}
			if !reflect.DeepEqual(doc.Delegations[historyID], history) || !reflect.DeepEqual(doc.Receipts, accepted.Document.Receipts) {
				t.Fatal("recovery rewrote historical result or accepted receipts")
			}
			if scope != "no work" && (doc.Actions[actionID].Status != "unknown" || doc.Actions[actionID].RequestKey != requestKey || doc.Resources[resourceID].Status != "unknown" ||
				doc.Resources[resourceID].ResourceID != accepted.Document.Resources[resourceID].ResourceID || doc.Resources[resourceID].RunID != accepted.Document.Resources[resourceID].RunID) {
				t.Fatal("recovery hid unknown delivery or changed an external effect identity")
			}
			retained, err := store.GetSnapshot(ctx, snapshot.TaskID, snapshot.ID)
			if err != nil || !retained.Available || retained.SHA256 != snapshot.SHA256 || !bytes.Equal(retained.Content, snapshot.Content) {
				t.Fatal("recovery replaced accepted snapshot bytes", err)
			}
			if err := store.Recover(ctx, epoch); err != nil {
				t.Fatal(err)
			}
			again, err := store.Get(ctx, first.Document.Task.ID)
			if err != nil || again.Document.Task.Revision != doc.Task.Revision || again.Document.LastSeq != doc.LastSeq || !reflect.DeepEqual(again.Document.Delegations, doc.Delegations) {
				t.Fatal("same epoch recovery repeated or redispatched an accepted role", err)
			}
		})
	}
}

func TestLiveAutopilotClaimedRoleCompletionCASRetainsResultAfterRestart(t *testing.T) {
	_, store, first := autopilotFixture(t)
	ctx := context.Background()
	snapshot := autopilotTestSnapshot(first.Document.Task.ID, `{"selected":"immutable fixture"}`, time.Now().Add(time.Hour))
	snapshot.Kind = "input"
	if err := store.PutSnapshot(ctx, snapshot, first.Document.Task.Epoch); err != nil {
		t.Fatal(err)
	}
	accepted := autopilotNextWrite(t, first.Document, "role_accepted")
	accepted.Document.Task.State = contract.Running
	stepID, delegationID := uuid.NewString(), uuid.NewString()
	execution := autopilotRoleExecution(t, first.Document.Task.ID, stepID, "recon", snapshot.ID)
	accepted.Document.Steps[stepID] = contract.Step{ID: stepID, Role: "recon", Status: "running", Input: json.RawMessage(`{}`)}
	accepted.Document.Delegations[delegationID] = contract.Delegation{ID: delegationID, StepID: stepID, PlanVersion: 1,
		Epoch: first.Document.Task.Epoch, Status: "running", Execution: execution}
	if _, err := store.Save(ctx, accepted); err != nil {
		t.Fatal(err)
	}
	completion := autopilotNextWrite(t, accepted.Document, "role_completed")
	result := &contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Selected fixtures were inspected.",
		Data:        json.RawMessage(`{"operation_refs":[],"exchange_refs":[],"setup_dependencies":[],"coverage":{"usable_operation_refs":[],"missing_inputs":[]}}`),
		Limitations: []string{}, Questions: []string{}}
	delegation := completion.Document.Delegations[delegationID]
	delegation.Status, delegation.Result = "completed", result
	completion.Document.Delegations[delegationID] = delegation
	step := completion.Document.Steps[stepID]
	step.Status = "completed"
	completion.Document.Steps[stepID] = step
	completion.Control = true
	if _, err := store.Save(ctx, completion); err != nil {
		t.Fatal(err)
	}
	stale := autopilotNextWrite(t, accepted.Document, "role_failed")
	if _, err := store.Save(ctx, stale); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("stale role completion overwrote the committed result", err)
	}
	if receipt, err := store.Save(ctx, completion); err != nil || receipt != completion.Receipt {
		t.Fatal("duplicate role completion lost its original receipt", receipt, err)
	}
	committed, err := store.Get(ctx, first.Document.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Recover(ctx, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	view, err := store.Get(ctx, first.Document.Task.ID)
	if err != nil || !reflect.DeepEqual(view.Document.Delegations[delegationID], committed.Document.Delegations[delegationID]) ||
		view.Document.Receipts[completion.Receipt.KeyHash] != completion.Receipt || !reflect.DeepEqual(view.Document.Delegations[delegationID].Execution, execution) {
		t.Fatal("restart rewrote committed role result, provenance or receipt", err)
	}
	retained, err := store.GetSnapshot(ctx, snapshot.TaskID, snapshot.ID)
	if err != nil || !bytes.Equal(retained.Content, snapshot.Content) || retained.SHA256 != snapshot.SHA256 {
		t.Fatal("restart replaced committed role's snapshot", err)
	}
}

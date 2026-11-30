package db

import (
	"encoding/json"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

func TestAutopilotBudgetIdentityAndValidation(t *testing.T) {
	in := contract.BudgetRequest{ID: uuid.NewString(), TaskID: uuid.NewString(), TaskRevision: 1, Epoch: "epoch-one", Kind: "model", BackendID: "local", InputTokens: 10, OutputTokens: 20}
	if !budgetRequestValid(in) {
		t.Fatal("valid model reservation rejected")
	}
	fingerprint := budgetRequestFingerprint(in)
	in.Epoch = "epoch-two"
	if fingerprint != budgetRequestFingerprint(in) {
		t.Fatal("runtime fence changed stable identity")
	}
	in.OutputTokens++
	if fingerprint == budgetRequestFingerprint(in) {
		t.Fatal("changed reservation retained identity")
	}
	in.InputTokens = -1
	if budgetRequestValid(in) {
		t.Fatal("negative reservation accepted")
	}
}

func TestAutopilotBudgetAdmissionOwnership(t *testing.T) {
	now := time.Now().UTC()
	v := &contract.View{Document: contract.Document{Task: contract.Task{Epoch: "epoch", State: contract.Running, BackendID: "local", ApprovedConstraintsRef: uuid.NewString(), StartedAt: now, DeadlineAt: now.Add(time.Minute)}, Resources: map[string]contract.Resource{}, Actions: map[string]contract.Action{}, Steps: map[string]contract.Step{}, Delegations: map[string]contract.Delegation{}}}
	in := contract.BudgetRequest{Epoch: "epoch", Kind: "target", PolicyRef: v.Document.Task.ApprovedConstraintsRef, ResourceID: uuid.NewString()}
	if validateBudgetAdmission(v, in, now) == nil {
		t.Fatal("unowned resource admitted")
	}
	step, action := uuid.NewString(), uuid.NewString()
	v.Document.Steps[step] = contract.Step{ID: step}
	v.Document.Delegations[uuid.NewString()] = contract.Delegation{StepID: step, Status: "completed"}
	v.Document.Actions[action] = contract.Action{ID: action, StepID: step, Status: "completed"}
	v.Document.Resources[in.ResourceID] = contract.Resource{ID: in.ResourceID, ActionID: action, Kind: "run", Status: "active"}
	if err := validateBudgetAdmission(v, in, now); err != nil {
		t.Fatal("owned run rejected after start action completed", err)
	}
	v.StopRequested = true
	if validateBudgetAdmission(v, in, now) == nil {
		t.Fatal("stopped task admitted")
	}
	v.StopRequested = false
	in.PolicyRef = uuid.NewString()
	if validateBudgetAdmission(v, in, now) == nil {
		t.Fatal("stale constraints admitted")
	}
}

func TestAutopilotBudgetPrepaidPayloadBound(t *testing.T) {
	p := autopilotBudgetPermit{Permit: contract.BudgetPermit{ID: uuid.NewString(), TaskID: uuid.NewString(), Epoch: string(make([]byte, 128)), Kind: "model", InputTokens: 1_000_000_000, OutputTokens: 1_000_000_000, Status: "settled", Estimated: true}, Fingerprint: budgetFingerprint("request"), Settlement: budgetFingerprint("settlement")}
	// Include worst-case escaped epoch bytes; normal UUID epochs are smaller.
	raw, err := json.Marshal(p)
	if err != nil || len(raw) > 1900 {
		t.Fatal("permit cannot settle inside prepaid row", len(raw), err)
	}
}

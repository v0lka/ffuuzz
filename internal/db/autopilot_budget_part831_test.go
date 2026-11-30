package db

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

func reproductionBudgetUnitFixture() (contract.Document, contract.BudgetRequest, contract.ReproductionAttempt) {
	task, step, delegation, action, resource := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	a := contract.ReproductionAttempt{ID: uuid.NewString(), Epoch: "epoch", ClaimID: uuid.NewString(), State: contract.AttemptRunning, Owner: contract.AttemptOwner{TaskID: task, PlanVersion: 1, StepID: step, DelegationID: delegation, ActionID: action, RequestKey: uuid.NewString()}, Source: contract.AttemptSource{OccurrenceRunID: uuid.NewString()}}
	d := contract.Document{
		Task:        contract.Task{ID: task, Epoch: a.Epoch, State: contract.Running, Revision: 1, PlanVersion: 1, ApprovedConstraintsRef: uuid.NewString(), StartedAt: time.Now(), DeadlineAt: time.Now().Add(time.Hour)},
		Steps:       map[string]contract.Step{step: {ID: step, Role: "triage", Status: "running"}},
		Delegations: map[string]contract.Delegation{delegation: {ID: delegation, StepID: step, PlanVersion: 1, Epoch: a.Epoch, Status: "running", Execution: &contract.DelegationExecution{RoleID: "triage"}}},
		Actions:     map[string]contract.Action{action: {ID: action, StepID: step, Kind: "reproduce", Status: "running", RequestKey: a.Owner.RequestKey}},
		Resources:   map[string]contract.Resource{resource: {ID: resource, ActionID: action, Kind: "reproduction", ResourceID: a.ID, RunID: a.Source.OccurrenceRunID, Status: "active"}},
	}
	in := contract.BudgetRequest{ID: uuid.NewString(), TaskID: task, TaskRevision: 1, Epoch: a.Epoch, Kind: "target", PolicyRef: d.Task.ApprovedConstraintsRef, ResourceID: resource, ClaimID: a.ClaimID}
	return d, in, a
}

func TestAutopilotReproductionBudgetRequiresExactLiveClaim(t *testing.T) {
	tests := []struct {
		name string
		edit func(*contract.Document, *contract.BudgetRequest, *contract.ReproductionAttempt)
	}{
		{"claim", func(_ *contract.Document, in *contract.BudgetRequest, _ *contract.ReproductionAttempt) {
			in.ClaimID = uuid.NewString()
		}},
		{"empty_claim", func(_ *contract.Document, in *contract.BudgetRequest, _ *contract.ReproductionAttempt) {
			in.ClaimID = ""
		}},
		{"task", func(_ *contract.Document, _ *contract.BudgetRequest, a *contract.ReproductionAttempt) {
			a.Owner.TaskID = uuid.NewString()
		}},
		{"epoch", func(_ *contract.Document, _ *contract.BudgetRequest, a *contract.ReproductionAttempt) {
			a.Epoch = "old-epoch"
		}},
		{"plan", func(d *contract.Document, _ *contract.BudgetRequest, _ *contract.ReproductionAttempt) {
			d.Task.PlanVersion++
		}},
		{"attempt", func(_ *contract.Document, _ *contract.BudgetRequest, a *contract.ReproductionAttempt) {
			a.ID = uuid.NewString()
		}},
		{"reserved", func(_ *contract.Document, _ *contract.BudgetRequest, a *contract.ReproductionAttempt) {
			a.State = contract.AttemptReserved
		}},
		{"unknown", func(_ *contract.Document, _ *contract.BudgetRequest, a *contract.ReproductionAttempt) {
			a.State = contract.AttemptUnknown
		}},
		{"terminal", func(_ *contract.Document, _ *contract.BudgetRequest, a *contract.ReproductionAttempt) {
			a.State = contract.AttemptCompleted
		}},
		{"occurrence", func(_ *contract.Document, _ *contract.BudgetRequest, a *contract.ReproductionAttempt) {
			a.Source.OccurrenceRunID = uuid.NewString()
		}},
		{"action", func(_ *contract.Document, _ *contract.BudgetRequest, a *contract.ReproductionAttempt) {
			a.Owner.ActionID = uuid.NewString()
		}},
		{"request_key", func(_ *contract.Document, _ *contract.BudgetRequest, a *contract.ReproductionAttempt) {
			a.Owner.RequestKey = uuid.NewString()
		}},
		{"step", func(_ *contract.Document, _ *contract.BudgetRequest, a *contract.ReproductionAttempt) {
			a.Owner.StepID = uuid.NewString()
		}},
		{"delegation", func(_ *contract.Document, _ *contract.BudgetRequest, a *contract.ReproductionAttempt) {
			a.Owner.DelegationID = uuid.NewString()
		}},
		{"retired_owner", func(d *contract.Document, _ *contract.BudgetRequest, a *contract.ReproductionAttempt) {
			owner := d.Delegations[a.Owner.DelegationID]
			owner.Status = "completed"
			d.Delegations[owner.ID] = owner
		}},
		{"owner_epoch", func(d *contract.Document, _ *contract.BudgetRequest, a *contract.ReproductionAttempt) {
			owner := d.Delegations[a.Owner.DelegationID]
			owner.Epoch = "old-epoch"
			d.Delegations[owner.ID] = owner
		}},
		{"owner_plan", func(d *contract.Document, _ *contract.BudgetRequest, a *contract.ReproductionAttempt) {
			owner := d.Delegations[a.Owner.DelegationID]
			owner.PlanVersion++
			d.Delegations[owner.ID] = owner
		}},
		{"owner_role", func(d *contract.Document, _ *contract.BudgetRequest, a *contract.ReproductionAttempt) {
			d.Delegations[a.Owner.DelegationID].Execution.RoleID = "fuzzer"
		}},
		{"owner_execution", func(d *contract.Document, _ *contract.BudgetRequest, a *contract.ReproductionAttempt) {
			owner := d.Delegations[a.Owner.DelegationID]
			owner.Execution = nil
			d.Delegations[owner.ID] = owner
		}},
		{"step_finished", func(d *contract.Document, _ *contract.BudgetRequest, a *contract.ReproductionAttempt) {
			step := d.Steps[a.Owner.StepID]
			step.Status = "completed"
			d.Steps[step.ID] = step
		}},
		{"action_finished", func(d *contract.Document, _ *contract.BudgetRequest, a *contract.ReproductionAttempt) {
			action := d.Actions[a.Owner.ActionID]
			action.Status = "completed"
			d.Actions[action.ID] = action
		}},
		{"resource_reserved", func(d *contract.Document, in *contract.BudgetRequest, _ *contract.ReproductionAttempt) {
			resource := d.Resources[in.ResourceID]
			resource.Status = "reserved"
			d.Resources[resource.ID] = resource
		}},
	}
	d, in, a := reproductionBudgetUnitFixture()
	if err := validateReproductionBudgetAdmission(d, in, &a); err != nil {
		t.Fatal("valid exact claim rejected", err)
	}
	if !budgetRequestValid(in) {
		t.Fatal("valid claim request rejected")
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, in, a := reproductionBudgetUnitFixture()
			tt.edit(&d, &in, &a)
			if err := validateReproductionBudgetAdmission(d, in, &a); !errors.Is(err, contract.ErrPermission) {
				t.Fatal("invalid authority admitted", err)
			}
		})
	}
	a.CancelRequested = true
	if err := validateReproductionBudgetAdmission(d, in, &a); !errors.Is(err, contract.ErrStopped) {
		t.Fatal("cancelled claim admitted", err)
	}
	if err := validateReproductionBudgetAdmission(d, in, nil); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("missing ledger admitted", err)
	}
}

func TestAutopilotBudgetClaimScopeAndReceiptIdentity(t *testing.T) {
	d, in, _ := reproductionBudgetUnitFixture()
	before := budgetRequestFingerprint(in)
	in.ClaimID = uuid.NewString()
	if before == budgetRequestFingerprint(in) {
		t.Fatal("changed execution claim retained budget receipt identity")
	}
	resource := d.Resources[in.ResourceID]
	resource.Kind = "run"
	d.Resources[in.ResourceID] = resource
	if err := validateBudgetAdmission(&contract.View{Document: d}, in, time.Now()); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("run accepted reproduction claim", err)
	}
	in.Kind, in.ResourceID, in.BackendID, in.OutputTokens = "model", "", "local", 128
	if budgetRequestValid(in) {
		t.Fatal("model accepted reproduction claim")
	}
	in.ClaimID = "invalid"
	in.Kind, in.ResourceID, in.BackendID, in.OutputTokens = "target", resource.ID, "", 0
	if budgetRequestValid(in) {
		t.Fatal("malformed execution claim accepted")
	}
	// The optional field leaves existing run/model receipt bytes unchanged.
	in.ClaimID = ""
	raw, err := json.Marshal(in)
	if err != nil || strings.Contains(string(raw), "ClaimID") {
		t.Fatal("empty claim changed legacy budget identity", string(raw), err)
	}
}

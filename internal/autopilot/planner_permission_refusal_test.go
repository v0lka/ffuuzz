package autopilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
)

// The fixture retains synthetic references from a local model run. The
// recorded host message was truncated, so the original constraints equality
// and the first permission gate hit by that run are UNKNOWN. This regression
// deliberately makes expected constraints equal the model's constraints. It
// isolates the independently proven, sufficient foreign-snapshot reason; it
// does not claim that this was the original trace's first failing check.
func TestPlannerLivePermissionRefusalIsolatesForeignSnapshotMembership(t *testing.T) {
	var evidence struct {
		Provenance struct {
			ConstraintsUnknown bool `json:"original_host_constraints_equality_unknown"`
			HostTruncated      bool `json:"host_message_content_truncated"`
		} `json:"provenance"`
		Selected string `json:"selected_snapshot_ref"`
		Proposal struct {
			Version        int64  `json:"version"`
			ConstraintsRef string `json:"constraints_ref"`
			Steps          []struct {
				ID           string                  `json:"id"`
				Role         string                  `json:"role"`
				Required     bool                    `json:"required"`
				DependsOn    []string                `json:"depends_on"`
				InputSources []contract.InputBinding `json:"input_sources"`
			} `json:"steps"`
		} `json:"proposal_reference_fields"`
	}
	raw, err := os.ReadFile("testdata/live_permission_snapshot.json")
	if err != nil || json.Unmarshal(raw, &evidence) != nil {
		t.Fatal("cannot read the bounded live reference fixture", err)
	}
	if !evidence.Provenance.ConstraintsUnknown || !evidence.Provenance.HostTruncated || len(evidence.Proposal.Steps) != 1 {
		t.Fatal("fixture lost the original evidence limitation")
	}
	step := evidence.Proposal.Steps[0]
	if step.Role != "recon" || !step.Required || len(step.InputSources) != 1 || step.InputSources[0].Kind != "snapshot" || step.InputSources[0].ID == evidence.Selected {
		t.Fatal("fixture no longer contains the actual foreign snapshot mismatch")
	}
	foreign := step.InputSources[0].ID
	f := foundation(t, false, 0)
	ctx := context.Background()
	// Both inputs are available and task-owned. Only A is selected. This makes
	// membership, rather than snapshot absence or ownership, the negative case.
	for _, snapshot := range []contract.Snapshot{
		{ID: evidence.Proposal.ConstraintsRef, Kind: "constraints", Content: []byte(fixturePolicy)},
		{ID: evidence.Selected, Kind: "input", Content: []byte(`{"selected":true}`)},
		{ID: foreign, Kind: "input", Content: []byte(`{"selected":false}`)},
	} {
		snapshot.TaskID, snapshot.ExpiresAt = f.id, time.Now().Add(time.Hour)
		if err := f.service.PutSnapshot(ctx, snapshot); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.service.SelectInputs(ctx, SelectInputsRequest{Command: f.cmd("live-reference-selection"), InputRefs: []string{evidence.Selected}, ConstraintsRef: evidence.Proposal.ConstraintsRef}); err != nil {
		t.Fatal(err)
	}
	before, err := f.service.Get(ctx, f.id)
	if err != nil {
		t.Fatal(err)
	}
	wire := factoryJSON(t, map[string]any{
		"version": evidence.Proposal.Version, "constraints_ref": evidence.Proposal.ConstraintsRef,
		"steps": []any{map[string]any{
			"id": step.ID, "role": step.Role, "required": step.Required, "depends_on": step.DependsOn,
			"objective": "Inspect the selected immutable saved metadata without target requests",
			"input":     map[string]any{"input_sources": step.InputSources},
		}},
	})
	// Correct only the mismatched snapshot reference. Every other wire byte,
	// including version, constraints, step identity and objective, is retained.
	foreignToken, selectedToken := factoryJSON(t, foreign), factoryJSON(t, evidence.Selected)
	if bytes.Count(wire, foreignToken) != 1 {
		t.Fatal("one-field control would change more than the source reference")
	}
	correctedWire := bytes.Replace(wire, foreignToken, selectedToken, 1)
	schema, _, err := roles.CompileToolSchema([]byte(plannerPlanSchema))
	if err != nil {
		t.Fatal(err)
	}
	plans := make([]contract.Plan, 2)
	for index, candidate := range [][]byte{wire, correctedWire} {
		value, parseErr := roles.ParseToolJSON(candidate)
		if parseErr != nil || schema.Validate(value) != nil || json.Unmarshal(candidate, &plans[index]) != nil {
			t.Fatal("reference-only fixture does not pass the actual advertised wire schema")
		}
		plans[index].InputVersion = 1
		if plans[index].ConstraintsRef != before.Document.Task.ConstraintsRef {
			t.Fatal("test failed to isolate membership from constraints equality")
		}
	}
	if err := f.service.validatePlannedSources(ctx, &before.Document, plans[0]); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("unselected source was not rejected by the exact membership boundary", err)
	}
	if err := f.service.validatePlannedSources(ctx, &before.Document, plans[1]); err != nil {
		t.Fatal("one-field source correction failed the membership boundary", err)
	}
	if _, err := f.service.ProposePlan(ctx, PutPlanRequest{Command: f.cmd("live-foreign-source"), Plan: plans[0]}); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("actual plan admission accepted an unselected snapshot", err)
	}
	denied, err := f.service.Get(ctx, f.id)
	if err != nil {
		t.Fatal(err)
	}
	if denied.Document.Task.Revision != before.Document.Task.Revision || denied.Document.Task.State != contract.Planning || denied.Document.Task.PlanVersion != 0 || len(denied.Document.Plans) != 0 || len(denied.Document.Steps) != 0 {
		t.Fatal("denied source partially saved a plan")
	}
	assertLivePermissionNoDispatch(t, denied)
	if _, err := f.service.ProposePlan(ctx, PutPlanRequest{Command: f.cmd("live-corrected-source"), Plan: plans[1]}); err != nil {
		t.Fatal("single corrected source did not prepare the plan", err)
	}
	accepted, err := f.service.Get(ctx, f.id)
	if err != nil {
		t.Fatal(err)
	}
	if accepted.Document.Task.State != contract.Ready || accepted.Document.Task.PlanVersion != 1 || len(accepted.Document.Plans) != 1 || len(accepted.Document.Steps) != 1 || !reflect.DeepEqual(accepted.Document.Task.InputRefs, []string{evidence.Selected}) {
		t.Fatal("corrected plan did not retain Ready and the original selection")
	}
	assertLivePermissionNoDispatch(t, accepted)
}

func assertLivePermissionNoDispatch(t *testing.T, view *contract.View) {
	t.Helper()
	task := view.Document.Task
	if !task.StartedAt.IsZero() || !task.DeadlineAt.IsZero() || len(view.Document.Delegations) != 0 || len(view.Document.Actions) != 0 || len(view.Document.Resources) != 0 || task.Usage.ChildLaunches != 0 || task.Usage.TargetAttempts != 0 || task.Usage.ModelCalls != 0 {
		t.Fatal("pre-Start reference admission dispatched role, model or target work")
	}
}

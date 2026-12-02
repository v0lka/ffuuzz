package autopilot

import (
	"context"
	"errors"
	"testing"

	"ffuuzz/internal/autopilot/contract"
)

func TestPlannerRejectsUnexecutableRoleSourcesBeforeStart(t *testing.T) {
	for _, scenario := range []string{"recon_result_only", "triage_snapshot", "triage_recon_result", "fuzzer_fuzzer_result"} {
		t.Run(scenario, func(t *testing.T) {
			f, snapshot := selectedPlannerFixture(t)
			switch scenario {
			case "recon_result_only":
				f.steps[1].Role = "recon"
			case "triage_snapshot":
				f.steps[1].Role = "triage"
				f.steps[1].Input = factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "snapshot", ID: snapshot}}})
			case "triage_recon_result":
				f.steps[1].Role = "triage"
			case "fuzzer_fuzzer_result":
				f.steps[0].Role = "fuzzer"
			}
			if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("invalid-role-source"), Plan: strictPlannerPlan(f)}); !errors.Is(err, contract.ErrInvalid) {
				t.Fatal("unexecutable role source reached an accepted plan", err)
			}
			view, err := f.service.Get(context.Background(), f.id)
			if err != nil || view.Document.Task.PlanVersion != 0 || len(view.Document.Plans) != 0 || len(view.Document.Delegations) != 0 || view.Document.Task.Usage.ChildLaunches != 0 {
				t.Fatal("rejected source changed accepted work", err)
			}
		})
	}
}

func TestPlannerAcceptsExecutableRoleSourceKindsAndDependencies(t *testing.T) {
	for _, scenario := range []string{"recon_snapshot_and_result", "fuzzer_recon_result", "fuzzer_snapshot", "triage_fuzzer_result"} {
		t.Run(scenario, func(t *testing.T) {
			f, snapshot := selectedPlannerFixture(t)
			switch scenario {
			case "recon_snapshot_and_result":
				f.steps[1].Role = "recon"
				f.steps[1].Input = factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "step_result", StepID: f.steps[0].ID}, {Kind: "snapshot", ID: snapshot}}})
			case "fuzzer_snapshot":
				f.steps[1].Input = factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "snapshot", ID: snapshot}}})
			case "triage_fuzzer_result":
				f.steps[0].Role = "fuzzer"
				f.steps[1].Role = "triage"
			}
			if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("valid-role-source"), Plan: strictPlannerPlan(f)}); err != nil {
				t.Fatal("valid role source was rejected", err)
			}
			if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
				t.Fatal("valid role source failed Start revalidation", err)
			}
		})
	}
}

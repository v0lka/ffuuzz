package autopilot

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
)

func TestRecoveredFuzzerReportRetainsStoppedRunAndFindingHistory(t *testing.T) {
	for _, started := range []bool{false, true} {
		t.Run(map[bool]string{false: "created_only", true: "known_stopped_run"}[started], func(t *testing.T) {
			f, old, host, backend, req := fuzzerContinuationFixture(t, started)
			before, _ := f.service.Get(context.Background(), f.id)
			previous := before.Document.FuzzerSteps[old.StepID]
			// Production readers address retained runs by ID. The basic backend
			// fixture keeps one mutable run, so retain the settled old projection
			// before a fresh campaign takes its current-run slot.
			backend.mu.Lock()
			saved := backend.run
			backend.mu.Unlock()
			host.ports.Run = func(_ context.Context, campaign, run string) (FuzzerRun, error) {
				if saved.ID != "" && campaign == saved.CampaignID && run == saved.ID {
					return saved, nil
				}
				backend.mu.Lock()
				defer backend.mu.Unlock()
				if backend.run.ID == run && backend.run.CampaignID == campaign {
					return backend.run, nil
				}
				// A queued new run has no row yet; another retained run is not
				// evidence that this exact pending ID has conflicting ownership.
				return FuzzerRun{}, contract.ErrNotFound
			}
			req.AcknowledgePreviousEffects = true
			r, err := f.service.ContinueStep(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			view, _ := f.service.Get(context.Background(), f.id)
			step := view.Document.Steps[r.EntityID]
			input, err := host.Prepare(context.Background(), RolePreparation{Task: view.Document.Task, Plan: *currentPlan(&view.Document), Step: step})
			if err != nil {
				t.Fatal(err)
			}
			clarifications, err := continuationInput(&view.Document, step.ID)
			if err != nil {
				t.Fatal(err)
			}
			value := roles.Input{SchemaVersion: 1, TaskID: f.id, StepID: step.ID, PlanVersion: 2, RoleID: "fuzzer", Objective: step.Objective, ConstraintsRef: f.constraints, Input: input, Continuation: clarifications}
			raw := factoryJSON(t, value)
			claim := uuid.NewString()
			delegation, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("report-fuzzer-successor"), PlanVersion: 2, StepID: step.ID, Execution: &contract.DelegationExecution{ClaimID: claim, RoleID: "fuzzer", BackendID: "local", ModelIdentity: "openai/fixture", ProfileSHA256: strings.Repeat("a", 64), InputSHA256: fuzzerDigest(raw), Input: raw}})
			if err != nil {
				t.Fatal(err)
			}
			binding := RoleBinding{TaskID: f.id, StepID: step.ID, DelegationID: delegation.EntityID, RoleID: "fuzzer", PlanVersion: 2, Input: value}
			freezeFuzzer(t, host, binding, backend)
			if _, err := host.create(context.Background(), binding); err != nil {
				t.Fatal(err)
			}
			if _, err := host.start(context.Background(), binding); err != nil {
				t.Fatal(err)
			}
			backend.mu.Lock()
			backend.run.Status = "FINISHED"
			backend.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if _, _, err := host.observe(ctx, binding, true); err != nil {
				t.Fatal(err)
			}
			candidate := fuzzerCandidate(t, host, binding, "run_terminal")
			if err := host.ValidateResult(ctx, binding, &candidate); err != nil {
				t.Fatal(err)
			}
			lease := &controlLease{service: f.service}
			lease.active.Store(true)
			defer lease.active.Store(false)
			if _, err := f.service.CompleteDelegation(context.WithValue(ctx, controlLeaseKey{}, lease), CompleteDelegationRequest{Command: f.cmd("report-fuzzer-ready"), DelegationID: delegation.EntityID, DispatchID: claim, Status: "completed", Result: &candidate}); err != nil {
				t.Fatal(err)
			}
			view, _ = f.service.Get(context.Background(), f.id)
			current := view.Document.FuzzerSteps[step.ID]
			runs := map[string]contract.ReportRun{current.RunID: {CampaignRef: current.CampaignID, RunRef: current.RunID, Status: "FINISHED", StatisticsAvailable: true, TestsTotal: 7, RawFindings: 1}}
			if started {
				runs[previous.RunID] = contract.ReportRun{CampaignRef: previous.CampaignID, RunRef: previous.RunID, Status: "STOPPED", StatisticsAvailable: true, TestsTotal: 5, RawFindings: 1}
			}
			findings := map[string]string{}
			for run := range runs {
				findings[run] = uuid.NewString()
			}
			ports := ReportCapturePorts{
				Run: func(_ context.Context, campaign, run string) (contract.ReportRun, error) {
					saved, ok := runs[run]
					if !ok || saved.CampaignRef != campaign {
						return contract.ReportRun{}, contract.ErrNotFound
					}
					return saved, nil
				},
				Findings: func(_ context.Context, _, run string, _, offset int) ([]string, error) {
					if offset > 0 {
						return []string{}, nil
					}
					return []string{findings[run]}, nil
				},
				Finding: func(_ context.Context, _, _, finding string, memberships []string) (contract.ReportFinding, error) {
					return contract.ReportFinding{FindingRef: finding, RunRefs: memberships, EvidenceRef: uuid.NewString(), EvidenceState: "ready", Evidence: []byte(`{"state":"ready","samples":[]}`)}, nil
				},
			}
			snapshot := reportServiceCapture(t, f, ports)
			source, _, err := f.service.GetReportSource(context.Background(), f.id, snapshot.ID)
			if err != nil {
				t.Fatal(err)
			}
			gap := "run_unavailable"
			wantRuns := 1
			if started {
				gap = "run_not_finished"
				wantRuns = 2
			}
			if len(source.Runs) != wantRuns || source.UniqueFindings != wantRuns || source.RawFindings != int64(wantRuns) || !slices.Contains(source.Gaps, gap) || slices.Contains(source.BlockingGaps, gap) || !reportGoalEligible(view.Document, source) {
				t.Fatal("recovered report hid history or blocked known settled work", source)
			}
			// Losing a previously existing run is still missing manifest data,
			// even though this step has a successful trusted successor.
			if started {
				delete(runs, previous.RunID)
				missing := reportServiceCapture(t, f, ports)
				lost, _, err := f.service.GetReportSource(context.Background(), f.id, missing.ID)
				if err != nil || lost.ManifestComplete || lost.CountsExact || !slices.Contains(lost.BlockingGaps, "run_unavailable") || reportGoalEligible(view.Document, lost) {
					t.Fatal("continuation concealed lost run history", lost, err)
				}
			}
		})
	}
}

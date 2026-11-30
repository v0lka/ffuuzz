package autopilot

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	spark "github.com/v0lka/sp4rk/llm"
)

func workspaceNoProgressReportFailure(t *testing.T) (fixture, *Workspace, *workspaceReportSourceFailureStore, *atomic.Int32, *atomic.Int32, contract.AutopilotStartRequest, contract.AutopilotCommandResult) {
	t.Helper()
	var calls atomic.Int32
	f, planner, children, _ := plannerRuntimeFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		return plannerFinish(t, "No useful next work"), nil
	}))
	ctx := context.Background()
	if _, err := f.service.ProposePlan(ctx, PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	store := &workspaceReportSourceFailureStore{memoryStore: f.store}
	store.fail.Store(true)
	f.service.store = store
	w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
	req := contract.AutopilotStartRequest{ExpectedRevision: f.cmd("revision").ExpectedRevision, PlanVersion: 1, ConstraintsRef: f.constraints}
	accepted, err := w.Start(ctx, f.id, "no-progress-start", req)
	if err != nil || !accepted.Accepted {
		t.Fatal(accepted, err)
	}
	before := workspaceAwait(t, f, func(v *contract.View) bool {
		w.runnerMu.Lock()
		defer w.runnerMu.Unlock()
		return store.writes.Load() == 1 && w.runners[f.id] == nil && !workspacePlannerActive(&v.Document)
	})
	if before.Document.Task.State != contract.Running || before.Document.ReportSeal != nil || workspaceAnalysisFinished(&before.Document) ||
		before.Document.ReportPendingFactsSHA256 != reportFactsSHA(before.Document) || calls.Load() != 1 || children.Load() != 0 {
		t.Fatal("failed capture did not retain an exact partial-report intent")
	}
	return f, w, store, &calls, children, req, accepted
}

func TestWorkspaceNoProgressStartRetryRepairsOnlyDurableReportPhase(t *testing.T) {
	f, w, store, calls, children, req, accepted := workspaceNoProgressReportFailure(t)
	ctx := context.Background()
	before, _ := f.service.Get(ctx, f.id)
	for range 2 {
		if _, err := w.Observe(ctx, f.id, 0); err != nil {
			t.Fatal(err)
		}
	}
	if store.writes.Load() != 1 || calls.Load() != 1 {
		t.Fatal("observation dispatched report or model work")
	}
	// A replacement application worker uses only the JSON-owned durable intent.
	w = &Workspace{service: f.service, planner: w.planner, reports: w.reports, runners: map[string]*workspaceRun{}}
	store.fail.Store(false)
	duplicate, err := w.Start(ctx, f.id, "no-progress-start", req)
	if err != nil || !duplicate.Accepted || *duplicate.Receipt != *accepted.Receipt {
		t.Fatal("retry did not retain the accepted Start receipt", err)
	}
	after := workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
	if after.Document.Task.State != contract.Partial || after.Document.Task.ReportRef == "" || store.writes.Load() != 2 ||
		calls.Load() != 1 || children.Load() != 0 || after.Document.Task.Usage != before.Document.Task.Usage ||
		len(after.Document.PlannerTurns) != len(before.Document.PlannerTurns) || len(after.Document.Delegations) != len(before.Document.Delegations) {
		t.Fatal("repair repeated analysis or lost partial-report finalization")
	}
	intents := 0
	for _, receipt := range after.Document.Receipts {
		if receipt.Kind == "report_requested" {
			intents++
		}
	}
	if intents != 0 {
		t.Fatal("Workspace completion required a second phase receipt", intents)
	}
	report, err := f.service.GetTaskReport(ctx, f.id, after.Document.Task.ReportRef)
	if err != nil || !report.ReporterRequired || !report.Fallback || report.CompletionEligible || len(report.PendingSteps) == 0 {
		t.Fatal("repair changed partial-report evidence or Reporter policy", err)
	}
	if result, err := w.Start(ctx, f.id, "no-progress-start", req); err != nil || !result.Accepted || calls.Load() != 1 || store.writes.Load() != 2 {
		t.Fatal("terminal retry repeated work", err)
	}
}

func TestWorkspaceReportIntentCannotBypassFreshGuidanceOrQuestions(t *testing.T) {
	for _, change := range []string{"guidance", "applied guidance", "question"} {
		t.Run(change, func(t *testing.T) {
			f, w, store, calls, _, req, _ := workspaceNoProgressReportFailure(t)
			ctx := context.Background()
			if change == "question" {
				if _, err := f.service.AskQuestion(ctx, MessageRequest{Command: f.cmd("new-question"), Text: "Which inputs should remain in scope?"}); err != nil {
					t.Fatal(err)
				}
			} else {
				message, err := f.service.AddMessage(ctx, MessageRequest{Command: f.cmd("new-guidance"), Text: "Perform a newly requested analysis before reporting"})
				if err != nil {
					t.Fatal(err)
				}
				if change == "applied guidance" {
					if _, err := f.service.ApplyMessage(ctx, ApplyMessageRequest{Command: f.cmd("ack-guidance"), MessageID: message.EntityID}); err != nil {
						t.Fatal(err)
					}
				}
			}
			store.fail.Store(false)
			if duplicate, err := w.Start(ctx, f.id, "no-progress-start", req); err != nil || !duplicate.Accepted {
				t.Fatal("accepted receipt became unavailable", err)
			}
			view, err := f.service.Get(ctx, f.id)
			if err != nil {
				t.Fatal(err)
			}
			w.runnerMu.Lock()
			workers := len(w.runners)
			w.runnerMu.Unlock()
			if workers != 0 || calls.Load() != 1 || store.writes.Load() != 1 || view.Document.Task.ReportRef != "" {
				t.Fatal("old report intent bypassed new facts or user input")
			}
			if change != "question" && view.Document.ReportPendingFactsSHA256 != "" {
				t.Fatal("changed report facts retained a stale phase intent")
			}
		})
	}
}

func TestWorkspaceStopAfterReportCaptureFailureKeepsCancellationAuthority(t *testing.T) {
	f, w, store, calls, children, _, _ := workspaceNoProgressReportFailure(t)
	store.fail.Store(false)
	if stopped, err := w.Stop(context.Background(), f.id, "stop-after-report-failure"); err != nil || !stopped.Accepted {
		t.Fatal("report intent blocked Stop", err)
	}
	view := workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
	if view.Document.Task.State != contract.Cancelled || !view.StopRequested || view.Document.Task.ReportRef == "" || calls.Load() != 1 || children.Load() != 0 {
		t.Fatal("report repair bypassed cancellation or repeated model work")
	}
}

func TestWorkspaceCanFinishAcceptedStopAfterReportCaptureFails(t *testing.T) {
	for _, retry := range []string{"original", "reopened workspace"} {
		t.Run(retry, func(t *testing.T) {
			f, w, store, calls, children, _, _ := workspaceNoProgressReportFailure(t)
			ctx := context.Background()
			const stopKey = "initial-stop"
			first, err := w.Stop(ctx, f.id, stopKey)
			if err != nil || !first.Accepted || first.Receipt == nil {
				t.Fatal(first, err)
			}
			failed := workspaceAwait(t, f, func(v *contract.View) bool {
				w.runnerMu.Lock()
				defer w.runnerMu.Unlock()
				return v.StopRequested && store.writes.Load() == 2 && w.runners[f.id] == nil
			})
			if failed.Document.Task.State != contract.Stopping || failed.Document.Task.ReportRef != "" {
				t.Fatal(failed.Document.Task)
			}

			// Observation leaves the saved Stop untouched after storage recovers.
			store.fail.Store(false)
			observation, err := w.Observe(ctx, f.id, 0)
			if err != nil || observation.Snapshot.Task.State != contract.Stopping || store.writes.Load() != 2 {
				t.Fatal(observation, err)
			}
			key := stopKey
			if retry == "reopened workspace" {
				key = f.id[:14] + "8" + f.id[15:]
			}
			result, err := w.Stop(ctx, f.id, key)
			if err != nil || !result.Accepted || result.Receipt == nil {
				t.Fatal(result, err)
			}
			if retry == "original" && *result.Receipt != *first.Receipt {
				t.Fatal("retry changed the original Stop receipt")
			}
			finished := workspaceAwait(t, f, func(v *contract.View) bool { return v.Document.Task.State.Terminal() })
			if finished.Document.Task.State != contract.Cancelled || !finished.StopRequested || finished.Document.Task.ReportRef == "" ||
				calls.Load() != 1 || children.Load() != 0 || store.writes.Load() != 3 {
				t.Fatal(finished.Document.Task, calls.Load(), children.Load(), store.writes.Load())
			}
			report, err := f.service.GetTaskReport(ctx, f.id, finished.Document.Task.ReportRef)
			if err != nil || !report.Fallback {
				t.Fatal(report, err)
			}
		})
	}
}

func TestWorkspaceReportIntentStaysPrivateAndUsesReservedCapacity(t *testing.T) {
	f, w, _, _, _, _, _ := workspaceNoProgressReportFailure(t)
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	intent := view.Document.ReportPendingFactsSHA256
	baseline := ""
	for _, turn := range view.Document.PlannerTurns {
		if turn.WorkspaceProgress != "" {
			baseline = turn.WorkspaceProgress
		}
	}
	if baseline == "" {
		t.Fatal("Workspace turn did not retain its private progress baseline")
	}
	withoutIntent := copyJSON(view.Document)
	withoutIntent.ReportPendingFactsSHA256 = ""
	if reportFactsSHA(withoutIntent) != reportFactsSHA(view.Document) || pendingReceipts(&withoutIntent) != pendingReceipts(&view.Document)+1 {
		t.Fatal("internal phase changed report provenance or lacked a prepaid receipt")
	}
	legacyDoc := copyJSON(withoutIntent)
	for id, turn := range legacyDoc.PlannerTurns {
		turn.WorkspaceProgress = ""
		legacyDoc.PlannerTurns[id] = turn
	}
	legacy, err := json.Marshal(legacyDoc)
	if err != nil || strings.Contains(string(legacy), "report_pending_facts_sha256") || strings.Contains(string(legacy), "workspace_progress") {
		t.Fatal("legacy document shape changed")
	}
	public, err := w.project(context.Background(), view)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(public)
	if err != nil || strings.Contains(string(raw), intent) || strings.Contains(string(raw), baseline) || strings.Contains(string(raw), "report_pending_facts_sha256") || strings.Contains(string(raw), "workspace_progress") {
		t.Fatal("private report intent escaped Workspace projection")
	}
	modelContext, err := plannerInitialContext(view)
	if err != nil || strings.Contains(modelContext, intent) || strings.Contains(modelContext, baseline) || strings.Contains(modelContext, "report_pending_facts_sha256") || strings.Contains(modelContext, "workspace_progress") {
		t.Fatal("private report intent escaped model context")
	}
	modelContext, err = w.planner.taskContext(context.Background(), f.id, 0, 8)
	if err != nil || strings.Contains(modelContext, intent) || strings.Contains(modelContext, baseline) || strings.Contains(modelContext, "report_pending_facts_sha256") || strings.Contains(modelContext, "workspace_progress") {
		t.Fatal("private report intent escaped model tool output")
	}
	modelContext, err = plannerBoundaryContext(view, view.Document.Task.GoalVersion, view.Document.Task.PlanVersion, nil, plannerReportingBinding{})
	if err != nil || strings.Contains(modelContext, intent) || strings.Contains(modelContext, baseline) || strings.Contains(modelContext, "report_pending_facts_sha256") || strings.Contains(modelContext, "workspace_progress") {
		t.Fatal("private report intent escaped model decision boundary")
	}
}

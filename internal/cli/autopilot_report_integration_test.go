package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
)

// Fuzzer completion and the pending mandatory Triage step are fixture data.
// Source capture, exact run/occurrence/evidence reads, Planner, native Reporter,
// model accounting, saved report and finalization use production components.
func reporterAcceptanceSource(t *testing.T) (*triageAcceptanceFixture, *contract.Snapshot, string) {
	t.Helper()
	f := newTriageAcceptanceFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	constraints := uuid.NewString()
	scope := rolePipelineJSON(t, map[string]any{"schema_version": 1, "targets": []any{map[string]any{"origin": "http://fixture.invalid", "allow_paths": []string{"/"}, "exclude_paths": []string{}, "methods": []string{"GET"}}}, "credentials": []any{}, "tools": map[string][]string{"planner": policy.ToolNames("planner"), "triage": policy.ToolNames("triage"), "reporter": policy.ToolNames("reporter")}, "redirects": "none"})
	if err := f.service.PutSnapshot(ctx, contract.Snapshot{ID: constraints, TaskID: f.task, Kind: "constraints", Content: scope, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	view, err := f.service.Get(ctx, f.task)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.ApproveConstraints(ctx, autopilot.ApproveConstraintsRequest{Command: f.command(t, "reporter-user-approval"), ConstraintsRef: constraints, Limits: view.Document.Task.Limits}); err != nil {
		t.Fatal(err)
	}
	ports, err := autopilotReportCapturePorts(f.service, f.ops, f.campaigns, f.campaigns)
	if err != nil {
		t.Fatal(err)
	}
	source, err := f.service.CaptureTaskReportSource(ctx, f.task, uuid.NewString(), ports)
	if err != nil {
		t.Fatal("real SQL report source capture failed", err)
	}
	stepID := uuid.NewString()
	view, err = f.service.Get(ctx, f.task)
	if err != nil {
		t.Fatal(err)
	}
	steps := []contract.Step{}
	for _, step := range view.Document.Steps {
		step.Status = "pending"
		steps = append(steps, step)
	}
	sort.Slice(steps, func(i, j int) bool { return steps[i].ID < steps[j].ID })
	steps = append(steps, contract.Step{ID: stepID, Role: "reporter", Objective: "Describe the captured task facts and remaining mandatory work", Input: rolePipelineJSON(t, contract.PlanStepInput{InputSources: []contract.InputBinding{{Kind: "snapshot", ID: source.ID}}}), DependsOn: []string{}})
	if _, err := f.service.PutPlan(ctx, autopilot.PutPlanRequest{Command: f.command(t, "reporter-plan"), Plan: contract.Plan{Version: 2, InputVersion: 1, ConstraintsRef: constraints, Steps: steps}}); err != nil {
		t.Fatal("Reporter plan rejected frozen source", err)
	}
	return f, source, stepID
}

func reporterAcceptanceDelegation(t *testing.T, f *triageAcceptanceFixture, stepID string) contract.Delegation {
	t.Helper()
	view, err := f.service.Get(context.Background(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range view.Document.Delegations {
		if d.StepID == stepID {
			return d
		}
	}
	t.Fatal("Reporter delegation missing")
	return contract.Delegation{}
}

func TestLiveAutopilotReporterFreezesSourcesPublishesAdviceAndFinalAccounting(t *testing.T) {
	f, source, stepID := reporterAcceptanceSource(t)
	var frozen contract.ReportSource
	if err := json.Unmarshal(source.Content, &frozen); err != nil || !frozen.ManifestComplete || !frozen.CountsExact || frozen.UniqueFindings != 1 || frozen.FindingRunAssociations != 1 || len(frozen.Runs) != 1 || frozen.Runs[0].RunRef != f.run || frozen.Usage.ModelCalls != 0 || len(frozen.Attempts) != 0 {
		t.Fatal("incorrect source facts", frozen, err)
	}
	// All Reporter tools must continue from the immutable capture after the
	// private replay source has disappeared. Reporter never opens the executor.
	if err := os.Remove(f.artifactPath); err != nil {
		t.Fatal(err)
	}
	planner, calls := triageAcceptancePlanner(t, f, func(w http.ResponseWriter, _ *http.Request, call int32, raw []byte) {
		name := "finish"
		var args any
		switch call {
		case 1:
			name, args = "delegate_role", map[string]any{"plan_version": 2, "step_id": stepID}
		case 2:
			var request struct {
				Tools []struct {
					Function struct {
						Name string `json:"name"`
					} `json:"function"`
				} `json:"tools"`
			}
			if err := json.Unmarshal(raw, &request); err != nil {
				t.Error(err)
			}
			advertised := map[string]bool{}
			for _, tool := range request.Tools {
				advertised[tool.Function.Name] = true
			}
			for _, tool := range append(policy.ToolNames("reporter"), "finish") {
				if !advertised[tool] {
					t.Errorf("Reporter tool not advertised: %s", tool)
				}
				delete(advertised, tool)
			}
			if len(advertised) != 0 {
				t.Error("Reporter received execution authority", advertised)
			}
			name, args = "get_task_report_input", map[string]int{"limit": 1, "offset": 0}
		case 3:
			if !strings.Contains(string(raw), f.finding) || !strings.Contains(string(raw), "unfinished_steps") {
				t.Error("Reporter did not receive complete task inventory and gap")
			}
			name, args = "get_finding_detail", map[string]string{"finding_ref": f.finding}
		case 4:
			name, args = "get_finding_evidence", map[string]string{"finding_ref": f.finding}
		case 5:
			if !strings.Contains(string(raw), frozen.Findings[0].EvidenceRef) {
				t.Error("Reporter did not receive snapshot-bound evidence")
			}
			result := contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "<script>advisory only</script>", Data: rolePipelineJSON(t, roles.ReporterData{PriorityFindingIDs: []string{}, Recommendations: []roles.Recommendation{{FindingID: f.finding, Category: "review_error_handling", Comment: "Review the observed server error"}}}), Limitations: []string{"The mandatory Triage step remains pending"}, Questions: []string{}}
			args = result
		case 6:
			args = map[string]string{"answer": "Reporter advice is saved; required Triage work is still pending."}
		default:
			t.Error("unexpected inference", call)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		triageAcceptanceReply(t, w, call, name, args)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	request := autopilot.PlannerRequest{TaskID: f.task, Key: "reporter-whole-role"}
	result, err := planner.Run(ctx, request)
	if err != nil || result.Status != "completed" || result.Failure != nil || calls.Load() != 6 || f.sends.Load() != 0 {
		t.Fatal("native Reporter chain failed", result, calls.Load(), f.sends.Load(), err)
	}
	d := reporterAcceptanceDelegation(t, f, stepID)
	if d.Status != "completed" || d.Result == nil || d.CleanupPending {
		t.Fatal("Reporter result was not durably completed", d)
	}
	publish := autopilot.PublishTaskReportRequest{TaskID: f.task, SourceRef: source.ID, ReporterDelegationRef: d.ID}
	saved, err := f.service.PublishTaskReport(ctx, publish)
	if err != nil {
		t.Fatal("report publication failed", err)
	}
	report, err := f.service.GetTaskReport(ctx, f.task, saved.ID)
	if err != nil || report.Fallback || !report.ManifestComplete || report.SourceSHA256 != source.SHA256 || report.Accounting.ModelCalls != 6 || report.Accounting.TargetAttempts != 0 || report.CompletionEligible || len(report.PriorityFindingIDs) != 0 || report.Summary != "<script>advisory only</script>" {
		t.Fatal("report mixed advice with facts or accounting cutoff", report, err)
	}
	page, total, err := f.service.TaskReportManifest(ctx, f.task, saved.ID, 1, 0)
	if err != nil || total != 1 || len(page) != 1 || page[0].FindingRef != f.finding || page[0].EvidenceRef != frozen.Findings[0].EvidenceRef || len(page[0].Evidence) != 0 {
		t.Fatal("empty priorities filtered the complete manifest", page, total, err)
	}
	page, total, err = f.service.TaskReportManifest(ctx, f.task, saved.ID, 1, 1)
	if err != nil || total != 1 || len(page) != 0 {
		t.Fatal(page, total, err)
	}
	rendered, err := f.service.RenderTaskReportSummary(ctx, f.task, saved.ID)
	if err != nil || strings.Contains(rendered, "<script>") || !strings.Contains(rendered, "&lt;script&gt;") {
		t.Fatal("model text rendered as markup", rendered, err)
	}
	if _, err := f.service.ExportTaskReport(ctx, f.task, saved.ID, 1); !errors.Is(err, contract.ErrLimit) {
		t.Fatal("oversized export silently truncated", err)
	}
	exported, err := f.service.ExportTaskReport(ctx, f.task, saved.ID, 1<<20)
	if err != nil || strings.Contains(string(exported), "PRIVATE_") || strings.Contains(string(exported), "file_path") {
		t.Fatal("export failed or leaked private capture", err)
	}
	again, err := f.service.PublishTaskReport(ctx, publish)
	if err != nil || !reflect.DeepEqual(saved, again) {
		t.Fatal("report retry changed saved source/accounting", err)
	}
	observed, err := planner.Run(ctx, request)
	if err != nil || !reflect.DeepEqual(result, observed) || calls.Load() != 6 {
		t.Fatal("report observation repeated inference", observed, calls.Load(), err)
	}
	unchanged, err := f.service.GetSnapshot(ctx, f.task, source.ID)
	if err != nil || !reflect.DeepEqual(source, unchanged) {
		t.Fatal("final model accounting rewrote immutable source", err)
	}
	budget, err := f.store.GetBudget(ctx, f.task)
	if err != nil || budget.Outstanding != 0 || budget.Usage.ModelCalls != 6 || budget.Usage.TargetAttempts != 0 {
		t.Fatal("Reporter budget did not settle", budget, err)
	}
	if _, err := f.service.Finalize(ctx, autopilot.FinalizeRequest{Command: f.command(t, "reporter-cannot-complete"), State: contract.Completed, ReportRef: saved.ID}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("Reporter finish bypassed required Triage", err)
	}
	if _, err := f.service.Finalize(ctx, autopilot.FinalizeRequest{Command: f.command(t, "reporter-partial"), State: contract.Partial, ReportRef: saved.ID}); err != nil {
		t.Fatal("factual partial report cannot finalize", err)
	}
	view, err := f.service.Get(ctx, f.task)
	if err != nil || view.Document.Task.State != contract.Partial || view.Document.Task.ReportRef != saved.ID || view.Document.Steps[f.step].Status != "pending" {
		t.Fatal("partial finalization lost required work", err)
	}
}

func TestLiveAutopilotReporterModelFailurePublishesStableFactualFallback(t *testing.T) {
	f, source, stepID := reporterAcceptanceSource(t)
	planner, calls := triageAcceptancePlanner(t, f, func(w http.ResponseWriter, _ *http.Request, call int32, _ []byte) {
		switch call {
		case 1:
			triageAcceptanceReply(t, w, call, "delegate_role", map[string]any{"plan_version": 2, "step_id": stepID})
		case 2:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"PRIVATE_MODEL_FAILURE","type":"invalid_request_error"}}`))
		case 3:
			triageAcceptanceReply(t, w, call, "finish", map[string]string{"answer": "Reporter failed; factual fallback is required."})
		default:
			t.Error("unexpected inference", call)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	request := autopilot.PlannerRequest{TaskID: f.task, Key: "reporter-model-failure"}
	result, err := planner.Run(ctx, request)
	if err != nil || result.Status != "completed" || calls.Load() != 3 {
		t.Fatal(result, calls.Load(), err)
	}
	d := reporterAcceptanceDelegation(t, f, stepID)
	if d.Status != "failed" || d.Result != nil || d.Failure == nil || d.CleanupPending {
		t.Fatal("model failure did not preserve durable role failure", d)
	}
	publish := autopilot.PublishTaskReportRequest{TaskID: f.task, SourceRef: source.ID, ReporterDelegationRef: d.ID}
	saved, err := f.service.PublishTaskReport(ctx, publish)
	if err != nil {
		t.Fatal("fallback publication failed", err)
	}
	report, err := f.service.GetTaskReport(ctx, f.task, saved.ID)
	if err != nil || !report.Fallback || report.CompletionEligible || report.Accounting.ModelCalls != 3 || strings.Contains(string(saved.Content), "PRIVATE_MODEL_FAILURE") || len(report.PriorityFindingIDs) != 0 {
		t.Fatal("fallback invented advice or lost final accounting", report, err)
	}
	page, total, err := f.service.TaskReportManifest(ctx, f.task, saved.ID, 50, 0)
	if err != nil || total != 1 || len(page) != 1 || page[0].FindingRef != f.finding {
		t.Fatal("fallback lost findings", page, total, err)
	}
	again, err := f.service.PublishTaskReport(ctx, publish)
	if err != nil || !reflect.DeepEqual(saved, again) || calls.Load() != 3 || f.sends.Load() != 0 {
		t.Fatal("fallback retry repeated effects or changed facts", err)
	}
	budget, err := f.store.GetBudget(ctx, f.task)
	if err != nil || budget.Outstanding != 0 || budget.Usage.ModelCalls != 3 || budget.Usage.TargetAttempts != 0 {
		t.Fatal("failed model accounting did not settle", budget, err)
	}
}

func TestLiveAutopilotReporterFallbackAfterStopCannotCompleteTask(t *testing.T) {
	f, source, _ := reporterAcceptanceSource(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stopped, err := f.service.Stop(ctx, f.command(t, "reporter-user-stop"))
	if err != nil || !stopped.Accepted {
		t.Fatal(stopped, err)
	}
	saved, err := f.service.PublishTaskReport(ctx, autopilot.PublishTaskReportRequest{TaskID: f.task, SourceRef: source.ID})
	if err != nil {
		t.Fatal("Stop prevented factual report publication", err)
	}
	report, err := f.service.GetTaskReport(ctx, f.task, saved.ID)
	if err != nil || !report.Fallback || report.CompletionEligible || report.Accounting.ModelCalls != 0 {
		t.Fatal("late fallback overrode Stop", report, err)
	}
	if _, err := f.service.Finalize(ctx, autopilot.FinalizeRequest{Command: f.command(t, "reporter-stop-completed"), State: contract.Completed, ReportRef: saved.ID}); !errors.Is(err, contract.ErrStopped) {
		t.Fatal("late report completed stopped task", err)
	}
	if _, err := f.service.Finalize(ctx, autopilot.FinalizeRequest{Command: f.command(t, "reporter-stop-cancelled"), State: contract.Cancelled, ReportRef: saved.ID}); err != nil {
		t.Fatal("cancelled task lost its factual report", err)
	}
}

func TestLiveAutopilotReporterRetainsDeletedFindingAndEveryApprovedPolicy(t *testing.T) {
	f := newTriageAcceptanceFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	original, err := f.service.GetSnapshot(ctx, f.task, f.constraints)
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string]*contract.Snapshot{original.ID: original}
	history := []string{}
	for _, tools := range [][]string{{"get_task_report_input"}, policy.ToolNames("reporter")} {
		id := uuid.NewString()
		scope := rolePipelineJSON(t, map[string]any{"schema_version": 1, "targets": []any{map[string]any{"origin": "http://fixture.invalid", "allow_paths": []string{"/"}, "exclude_paths": []string{}, "methods": []string{"GET"}}}, "credentials": []any{}, "tools": map[string][]string{"planner": policy.ToolNames("planner"), "triage": policy.ToolNames("triage"), "reporter": tools}, "redirects": "none"})
		if err := f.service.PutSnapshot(ctx, contract.Snapshot{ID: id, TaskID: f.task, Kind: "constraints", Content: scope, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		view, err := f.service.Get(ctx, f.task)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.ApproveConstraints(ctx, autopilot.ApproveConstraintsRequest{Command: f.command(t, "reporter-policy-"+id), ConstraintsRef: id, Limits: view.Document.Task.Limits}); err != nil {
			t.Fatal(err)
		}
		snapshot, err := f.service.GetSnapshot(ctx, f.task, id)
		if err != nil {
			t.Fatal(err)
		}
		expected[id] = snapshot
		history = append(history, id)
	}
	// Finding retention and occurrence retention are separate. Removing the
	// mutable detail before capture must preserve its historical membership.
	if _, err := f.database.DB.ExecContext(ctx, `DELETE FROM findings WHERE id=$1`, f.finding); err != nil {
		t.Fatal(err)
	}
	ports, err := autopilotReportCapturePorts(f.service, f.ops, f.campaigns, f.campaigns)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := f.service.CaptureTaskReportSource(ctx, f.task, uuid.NewString(), ports)
	if err != nil {
		t.Fatal("deleted detail prevented report capture", err)
	}
	source, _, err := f.service.GetReportSource(ctx, f.task, snapshot.ID)
	if err != nil || !source.ManifestComplete || !source.CountsExact || source.UniqueFindings != 1 || source.FindingRunAssociations != 1 || len(source.Findings) != 1 || len(source.Gaps) == 0 {
		t.Fatal("retained occurrence was interpreted as a clean run", source, err)
	}
	finding := source.Findings[0]
	if finding.FindingRef != f.finding || !reflect.DeepEqual(finding.RunRefs, []string{f.run}) || finding.Type != "unknown" || finding.Status != "unknown" || finding.Severity != "unknown" || finding.EvidenceState != "unavailable" || !canonicalReconID(finding.EvidenceRef) {
		t.Fatal("missing finding lost its identity or acquired evidence", finding)
	}
	if !reflect.DeepEqual(source.ConstraintHistory, history) || len(source.Constraints) != len(expected) || source.ApprovedConstraintsRef != history[1] {
		t.Fatal("intermediate user approval disappeared from report history", source.ConstraintHistory, source.Constraints)
	}
	for _, identity := range source.Constraints {
		want := expected[identity.Ref]
		if want == nil || !identity.Available || identity.SHA256 != want.SHA256 || string(identity.Policy) != string(want.Content) {
			t.Fatal("report policy identity differs from its immutable approval", identity)
		}
	}
	saved, err := f.service.PublishTaskReport(ctx, autopilot.PublishTaskReportRequest{TaskID: f.task, SourceRef: snapshot.ID})
	if err != nil {
		t.Fatal(err)
	}
	report, err := f.service.GetTaskReport(ctx, f.task, saved.ID)
	if err != nil || !report.Fallback || !report.ManifestComplete || report.CompletionEligible || report.Accounting.ModelCalls != 0 || report.Accounting.TargetAttempts != 0 || f.sends.Load() != 0 {
		t.Fatal("missing detail became successful coverage or triggered work", report, err)
	}
	page, total, err := f.service.TaskReportManifest(ctx, f.task, saved.ID, 50, 0)
	if err != nil || total != 1 || len(page) != 1 || page[0].FindingRef != f.finding || page[0].EvidenceState != "unavailable" {
		t.Fatal("fallback manifest hid the deleted detail", page, total, err)
	}
}

func TestLiveAutopilotReporterNeedsInputPreservesQuestionAndFrozenSource(t *testing.T) {
	f, source, stepID := reporterAcceptanceSource(t)
	const question = "Which finding should receive a manual review before the next task?"
	planner, calls := triageAcceptancePlanner(t, f, func(w http.ResponseWriter, _ *http.Request, call int32, _ []byte) {
		switch call {
		case 1:
			triageAcceptanceReply(t, w, call, "delegate_role", map[string]any{"plan_version": 2, "step_id": stepID})
		case 2:
			result := contract.RoleResult{SchemaVersion: 1, Outcome: "needs_input", Summary: "The captured facts are available; review priorities need user input.", Data: rolePipelineJSON(t, roles.ReporterData{PriorityFindingIDs: []string{}, Recommendations: []roles.Recommendation{}}), Limitations: []string{}, Questions: []string{question}}
			triageAcceptanceReply(t, w, call, "finish", result)
		default:
			t.Error("unexpected inference", call)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	result, err := planner.Run(ctx, autopilot.PlannerRequest{TaskID: f.task, Key: "reporter-needs-input"})
	if err != nil || result.Status != "waiting_user" || result.Failure != nil || result.Reply != question || calls.Load() != 2 {
		t.Fatal("Reporter question interrupted the native chain", result, calls.Load(), err)
	}
	d := reporterAcceptanceDelegation(t, f, stepID)
	if d.Status != "needs_input" || d.Result == nil || !reflect.DeepEqual(d.Result.Questions, []string{question}) || d.CleanupPending {
		t.Fatal("Reporter question was not durably completed", d)
	}
	view, err := f.service.Get(ctx, f.task)
	if err != nil || view.Document.Task.State != contract.WaitingUser {
		t.Fatal("Reporter question did not put the task in waiting_user", err)
	}
	questionCount := 0
	for _, message := range view.Document.Messages {
		if message.Kind == "question" && message.Text == question {
			questionCount++
		}
	}
	if questionCount != 1 {
		t.Fatal("Reporter question was duplicated or lost", questionCount)
	}
	saved, err := f.service.PublishTaskReport(ctx, autopilot.PublishTaskReportRequest{TaskID: f.task, SourceRef: source.ID, ReporterDelegationRef: d.ID})
	if err != nil {
		t.Fatal("Reporter question invalidated the original report source", err)
	}
	report, err := f.service.GetTaskReport(ctx, f.task, saved.ID)
	if err != nil || report.Fallback || report.CompletionEligible || !reflect.DeepEqual(report.Questions, []string{question}) || report.ReportingStatus != "needs_input" || report.QuestionCount != 1 || len(report.QuestionRefs) != 1 || len(report.PendingSteps) != 2 || report.SourceSHA256 != source.SHA256 || report.Accounting.ModelCalls != 2 || f.sends.Load() != 0 {
		t.Fatal("saved report discarded the unanswered question or replaced source facts", report, err)
	}
	unchanged, err := f.service.GetSnapshot(ctx, f.task, source.ID)
	if err != nil || !reflect.DeepEqual(source, unchanged) {
		t.Fatal("Reporter question rewrote the immutable source", err)
	}
	if _, err := f.service.Finalize(ctx, autopilot.FinalizeRequest{Command: f.command(t, "reporter-question-completed"), State: contract.Completed, ReportRef: saved.ID}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("unanswered Reporter question allowed task completion", err)
	}
	if _, err := f.service.Finalize(ctx, autopilot.FinalizeRequest{Command: f.command(t, "reporter-question-partial"), State: contract.Partial, ReportRef: saved.ID}); err != nil {
		t.Fatal("unanswered Reporter question prevented factual partial publication", err)
	}
}

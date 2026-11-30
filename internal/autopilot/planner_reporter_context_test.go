package autopilot

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	spark "github.com/v0lka/sp4rk/llm"
)

// Exercise the real host handoff and native tool history that overflowed the
// small model window. Private transport replay has its own wire tests; the
// 738+697 allowance below reproduces the two observed continuation estimates,
// including their framing, without retaining model reasoning or opening a
// provider connection. This is a regression fixture, not a bound on reasoning.
func TestPlannerReporterContinuationContextFootprint(t *testing.T) {
	const contextTokens, outputTokens = 8192, 2048
	const goal = "Inspect the selected saved HTTP recording and report its usable coverage and missing inputs. This is a read-only task with no target traffic. Propose exactly one required Recon step using the selected snapshot. The application will prepare the Reporter step after Recon finishes. After user Start, delegate the accepted steps and use their saved results. Do not add Fuzzer or Triage steps. Keep HTTP and reproduction disabled."
	var f fixture
	var calls atomic.Int32
	f, planner, reconCalls, _ := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		call := calls.Add(1)
		switch call {
		case 1:
			return plannerResponse(t, "delegate_role", map[string]any{"plan_version": 1, "step_id": f.steps[0].ID}), nil
		case 2:
			return plannerFinish(t, "Recon committed; prepare the Reporter interaction."), nil
		case 3, 4, 5, 6:
			messages := spark.NewSimpleTokenCounter().CountMessages(request.Messages)
			toolTokens := spark.EstimateToolDefinitions(request.Tools)
			privateTokens := []int{0, 738, 738 + 697, 738 + 697}[call-3]
			total, guard := messages+toolTokens+privateTokens+request.MaxTokens, contextTokens*9/10
			t.Logf("Reporter interaction call=%d messages=%d tools=%d private_fixture=%d output=%d total=%d guard=%d", call-2, messages, toolTokens, privateTokens, request.MaxTokens, total, guard)
			if request.MaxTokens != outputTokens || messages == 0 || toolTokens == 0 || total > guard {
				t.Error("Reporter continuation exceeds the unchanged configured guard", total, guard)
			}
			view, err := f.service.Get(context.Background(), f.id)
			if err != nil {
				return nil, err
			}
			wantDelegations := 1
			if call >= 5 {
				wantDelegations = 2
			}
			if view.Document.Task.PlanVersion != 2 || len(view.Document.Plans) != 2 || len(view.Document.Delegations) != wantDelegations {
				t.Error("Reporter continuation changed accepted work or skipped committed Recon")
			}
			reporterStep := ""
			for _, step := range view.Document.Steps {
				if step.Role == "reporter" {
					reporterStep = step.ID
				}
			}
			if reporterStep == "" {
				t.Error("host did not prepare the Reporter step")
			}
			if !strings.HasPrefix(request.Messages[0].Content, "FFUUZZ Planner reporting handoff:") {
				t.Error("host Reporter handoff retained the generic execution purpose")
			}
			var initial, boundary struct {
				Goal            string `json:"goal"`
				ReportingStepID string `json:"reporting_step_id"`
			}
			if json.Unmarshal([]byte(request.Messages[1].Content), &initial) != nil || json.Unmarshal([]byte(request.Messages[len(request.Messages)-1].Content), &boundary) != nil || initial.Goal != goal || initial.ReportingStepID != reporterStep || boundary.ReportingStepID != reporterStep {
				t.Error("Reporter purpose lost its original goal or exact accepted target")
			}
			if call == 3 {
				for _, message := range request.Messages {
					if message.Role == "assistant" || message.Role == "tool" {
						t.Error("fresh Reporter interaction inherited the finished analysis history")
					}
				}
				return plannerResponse(t, "get_task_context", map[string]any{}), nil
			}
			if call == 4 {
				return plannerResponse(t, "delegate_role", map[string]any{"plan_version": 2, "step_id": reporterStep}), nil
			}
			if call == 5 {
				return plannerResponse(t, "get_step_result", map[string]any{"step_id": reporterStep}), nil
			}
			foundPage, foundResult := false, false
			for _, message := range request.Messages {
				if message.Role != "tool" {
					continue
				}
				var page struct {
					PlanVersion int64           `json:"plan_version"`
					Steps       []contract.Step `json:"steps"`
				}
				// The native ContextWindow surrounds untrusted tool output
				// with its injection fence; inspect the JSON inside that fence.
				start, end := strings.IndexByte(message.Content, '{'), strings.LastIndexByte(message.Content, '}')
				if start >= 0 && end >= start {
					var saved struct {
						Observation DelegationObservation `json:"observation"`
						Result      *contract.RoleResult  `json:"result"`
					}
					if json.Unmarshal([]byte(message.Content[start:end+1]), &saved) == nil && saved.Observation.StepID == reporterStep && saved.Result != nil && saved.Result.Outcome == "ready" {
						foundResult = true
					}
				}
				if start < 0 || end < start || json.Unmarshal([]byte(message.Content[start:end+1]), &page) != nil || page.PlanVersion != 2 || len(page.Steps) != 2 {
					continue
				}
				for _, step := range page.Steps {
					foundPage = foundPage || step.ID == reporterStep && step.Role == "reporter" && step.Status == "pending"
				}
			}
			if !foundPage || !foundResult {
				t.Error("continuation omitted an actual accepted-step page or committed Reporter result")
			}
			return plannerFinish(t, "Reporter committed."), nil
		default:
			t.Error("unexpected repeated Planner inference")
			return nil, contract.ErrInvalid
		}
	}))
	f.steps[0].Objective = "Inspect selected saved HTTP recording coverage and identify missing read-only inputs"
	if _, err := f.service.ReviseGoal(context.Background(), ReviseGoalRequest{Command: f.cmd("continuation-goal"), Goal: goal, Reason: "Reproduce the saved-metadata Reporter continuation context"}); err != nil {
		t.Fatal(err)
	}
	planner.options.ContextTokens = contextTokens
	model := planner.model
	planner.model = func(ctx context.Context, taskID string, contextTokens int) (RoleModel, error) {
		resolved, err := model(ctx, taskID, contextTokens)
		resolved.OutputTokens = outputTokens
		return resolved, err
	}
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("continuation-plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("continuation-start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	if observed, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "continuation-recon"}); err != nil || observed.Status != "completed" {
		t.Fatal(observed, err)
	}
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil || reconCalls.Load() != 2 || view.Document.Steps[f.steps[0].ID].Status != "completed" || len(view.Document.Delegations) != 1 {
		t.Fatal("Recon did not commit its host-validated result", err)
	}
	limits := view.Document.Task.Limits
	old, err := f.service.GetSnapshot(context.Background(), f.id, f.constraints)
	if err != nil {
		t.Fatal(err)
	}
	policy := strings.Replace(string(old.Content), `"recon":["inspect_inputs","get_endpoint_tree"]`, `"recon":["inspect_inputs","get_endpoint_tree"],"reporter":["get_task_report_input","get_step_result","get_finding_detail","get_finding_evidence"]`, 1)
	approved := addPolicy(t, f, policy)
	if _, err := f.service.ApproveConstraints(context.Background(), ApproveConstraintsRequest{Command: f.cmd("continuation-report-permission"), ConstraintsRef: approved, Limits: view.Document.Task.Limits}); err != nil {
		t.Fatal(err)
	}
	host, err := NewReporterHost(f.service)
	if err != nil {
		t.Fatal(err)
	}
	var reporterCalls atomic.Int32
	planner.roles.ports.Prepare, planner.roles.ports.Tools = host.Prepare, host.Tools
	planner.roles.ports.ValidateResult, planner.roles.ports.Cleanup = host.ValidateResult, host.Cleanup
	planner.roles.ports.Model = func(context.Context, string, int) (RoleModel, error) {
		return RoleModel{ModelIdentity: "openai/fixture", OutputTokens: 1024, Caller: factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
			if reporterCalls.Add(1) == 1 {
				return plannerResponse(t, "get_task_report_input", map[string]any{"limit": 1}), nil
			}
			return factoryFinish(t, contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Saved task facts summarized", Data: factoryJSON(t, roles.ReporterData{PriorityFindingIDs: []string{}, Recommendations: []roles.Recommendation{}}), Limitations: []string{}, Questions: []string{}}), nil
		})}, nil
	}
	w := &Workspace{service: f.service, planner: planner, reports: reportServiceEmptyPorts(t), runners: map[string]*workspaceRun{}}
	if err := w.finishTaskReport(context.Background(), f.id); err != nil {
		t.Fatal(err)
	}
	view, err = f.service.Get(context.Background(), f.id)
	if err != nil || calls.Load() != 6 || reporterCalls.Load() != 2 || len(view.Document.Delegations) != 2 || view.Document.Task.State != contract.Completed || view.Document.Task.Usage.TargetAttempts != 0 || view.Document.Task.PlanVersion != 2 || view.Document.Task.Usage.Replans != 1 || view.Document.Task.Limits != limits {
		t.Fatal("full native Reporter handoff failed", err, calls.Load(), reporterCalls.Load(), view.Document.Task)
	}
	report, err := f.service.GetTaskReport(context.Background(), f.id, view.Document.Task.ReportRef)
	if err != nil || report.Fallback || report.ReportingStatus != "completed" {
		t.Fatal("Reporter result was replaced by a fallback report", err, report)
	}
}

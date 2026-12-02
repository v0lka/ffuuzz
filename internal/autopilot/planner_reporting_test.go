package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	plannersdk "ffuuzz/internal/autopilot/planner"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

func plannerReportingFixture(t *testing.T, caller factoryCaller, extraSteps ...int) (fixture, *Planner, PlannerRequest) {
	t.Helper()
	f, planner, _, _ := plannerRuntimeFixture(t, caller)
	if len(extraSteps) > 0 {
		for index := range extraSteps[0] {
			step := f.steps[0]
			step.ID = plannerStepID(f.id, index+1)
			step.Objective = "Inspect another selected metadata aspect " + step.ID
			f.steps = append(f.steps, step)
		}
	}
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("report-purpose-plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("report-purpose-start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	sourceID, stepID := uuid.NewString(), uuid.NewString()
	if _, err := f.service.CaptureTaskReportSource(context.Background(), f.id, sourceID, reportServiceEmptyPorts(t)); err != nil {
		t.Fatal(err)
	}
	step := contract.Step{ID: stepID, Role: "reporter", Objective: "Summarize saved task facts", Input: factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "snapshot", ID: sourceID}}}), DependsOn: []string{}, Required: false}
	steps := append(append([]contract.Step{}, f.steps...), step)
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("report-purpose-target"), Plan: contract.Plan{Version: 2, ConstraintsRef: f.constraints, Steps: steps}}); err != nil {
		t.Fatal(err)
	}
	return f, planner, PlannerRequest{TaskID: f.id, Key: "report-purpose", reportingStepID: stepID, reportingSourceID: sourceID, reportingPlanVersion: 2}
}

func TestPlannerReportingTargetSurvivesTruncatedCandidatePage(t *testing.T) {
	var request PlannerRequest
	f, planner, req := plannerReportingFixture(t, factoryCaller(func(_ context.Context, call spark.ChatRequest) (*spark.ChatResponse, error) {
		var initial, boundary struct {
			ReportingStepID string                   `json:"reporting_step_id"`
			Execution       *plannerExecutionContext `json:"execution_context"`
		}
		if json.Unmarshal([]byte(call.Messages[1].Content), &initial) != nil || json.Unmarshal([]byte(call.Messages[len(call.Messages)-1].Content), &boundary) != nil || initial.ReportingStepID != request.reportingStepID || boundary.ReportingStepID != request.reportingStepID || boundary.Execution == nil || !boundary.Execution.Truncated || len(boundary.Execution.CandidateSteps) != 8 {
			return nil, errors.New("explicit reporting target disappeared behind the candidate page")
		}
		for _, candidate := range boundary.Execution.CandidateSteps {
			if candidate.ID == request.reportingStepID {
				return nil, errors.New("fixture did not place the target outside the candidate page")
			}
		}
		for _, tool := range call.Tools {
			if tool.Name == "finish" {
				return nil, errors.New("unfinished reporting purpose advertised finish")
			}
		}
		return plannerFinish(t, "An unsupported early finish must be rejected"), nil
	}), 8)
	request = req
	observed, err := planner.Run(context.Background(), req)
	view, readErr := f.service.Get(context.Background(), f.id)
	if err != nil || readErr != nil || observed.Status != "failed" || observed.Failure == nil || observed.Failure.Code != "REPORTING_INCOMPLETE" || len(view.Document.Delegations) != 0 {
		t.Fatal("reporting purpose accepted an early finish or secretly dispatched work", observed, err, readErr)
	}
}

func TestPlannerReportingBindingRejectsPartialIdentity(t *testing.T) {
	f, planner, req := plannerReportingFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		t.Fatal("binding validation must not call a model")
		return nil, contract.ErrInvalid
	}))
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	if err := (plannerReportingBinding{sourceID: req.reportingSourceID}).check(context.Background(), planner.service, view); !errors.Is(err, contract.ErrInvalid) {
		t.Fatal("source-only reporting binding was silently accepted", err)
	}
}

func TestPlannerReportingRejectsInvalidPurposeBeforeInference(t *testing.T) {
	for _, kind := range []string{"pre_start", "missing_target", "wrong_role", "wrong_source", "missing_source", "missing_version", "wrong_version", "forged_kind", "forged_envelope", "foreign_snapshot", "changed_bytes", "expired", "stale_facts", "target_replaced", "target_removed", "stop"} {
		t.Run(kind, func(t *testing.T) {
			var calls atomic.Int32
			f, planner, req := plannerReportingFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls.Add(1)
				return plannerFinish(t, "No invalid binding may reach inference"), nil
			}))
			if kind == "stale_facts" {
				if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("report-new-guidance"), Text: "New guidance invalidates the frozen report source"}); err != nil {
					t.Fatal(err)
				}
			} else {
				f.store.mu.Lock()
				view := f.store.docs[f.id]
				snapshotKey := f.id + req.reportingSourceID
				snapshot := f.store.snapshots[snapshotKey]
				switch kind {
				case "pre_start":
					view.Document.Task.StartedAt, view.Document.Task.State = time.Time{}, contract.Ready
				case "missing_target":
					req.reportingStepID = uuid.NewString()
				case "wrong_role":
					req.reportingStepID = f.steps[0].ID
				case "wrong_source":
					req.reportingSourceID = uuid.NewString()
				case "missing_source":
					req.reportingSourceID = ""
				case "missing_version":
					req.reportingPlanVersion = 0
				case "wrong_version":
					req.reportingPlanVersion--
				case "forged_kind":
					snapshot.Kind = "input"
				case "forged_envelope":
					var source contract.ReportSource
					if json.Unmarshal(snapshot.Content, &source) != nil {
						t.Fatal("invalid report fixture")
					}
					source.TaskID = uuid.NewString()
					snapshot.Content = factoryJSON(t, source)
					snapshot.SHA256 = fuzzerDigest(snapshot.Content)
				case "foreign_snapshot":
					snapshot.TaskID = uuid.NewString()
				case "changed_bytes":
					snapshot.Content = append(snapshot.Content, ' ')
				case "expired":
					snapshot.ExpiresAt = time.Now().Add(-time.Second)
				case "target_replaced":
					step := view.Document.Steps[req.reportingStepID]
					step.Objective = "Changed outside the accepted immutable definition"
					view.Document.Steps[step.ID] = step
				case "target_removed":
					view.Document.Plans[1].Steps = view.Document.Plans[1].Steps[:1]
				case "stop":
					view.StopRequested = true
				}
				f.store.docs[f.id], f.store.snapshots[snapshotKey] = view, snapshot
				f.store.mu.Unlock()
			}
			if observed, err := planner.Run(context.Background(), req); (err == nil && (observed.Status != "failed" || observed.Failure == nil)) || calls.Load() != 0 {
				t.Fatal("invalid reporting purpose reached inference or completed successfully", kind, observed, err, calls.Load())
			}
		})
	}
}

func TestPlannerReportingDelegationSchemaBindsExactTargetAndVersion(t *testing.T) {
	f, planner, req := plannerReportingFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		t.Fatal("schema inspection must not infer")
		return nil, contract.ErrInvalid
	}))
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := planner.bindReporting(context.Background(), req, view)
	if err != nil {
		t.Fatal(err)
	}
	catalog := planner.phaseToolsPrepared(f.id, uuid.NewString(), uuid.NewString(), view, nil, binding)
	var schema json.RawMessage
	for _, tool := range catalog {
		if tool.Name() == "delegate_role" {
			schema = tool.InputSchema()
		}
	}
	if schema == nil {
		t.Fatal("reporting delegation schema missing")
	}
	ordinary := plannerBoundSchemas(t, view)["delegate_role"]
	for _, provider := range []bool{false, true} {
		raw := schema
		if provider {
			raw = spark.SanitizeSchemaForOpenAINonStrict(raw)
		}
		for _, target := range []string{req.reportingStepID, f.steps[0].ID, uuid.NewString(), "recon-1"} {
			for _, version := range []int64{0, 1, 2, 3, 4, 5} {
				args := map[string]any{"plan_version": version, "step_id": target}
				if plannerBoundAccepts(t, raw, args) != (target == req.reportingStepID && version == req.reportingPlanVersion) {
					t.Fatal("reporting delegation admitted a different target/version", provider, target == req.reportingStepID, version)
				}
			}
		}
	}
	if !plannerBoundAccepts(t, ordinary, map[string]any{"plan_version": 1, "step_id": f.steps[0].ID}) || !plannerBoundAccepts(t, ordinary, map[string]any{"plan_version": 3, "step_id": uuid.NewString()}) {
		t.Fatal("reporting purpose narrowed the ordinary delegation schema")
	}
}

func TestPlannerReportingReadCatalogBindsExactTarget(t *testing.T) {
	f, planner, req := plannerReportingFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		t.Fatal("catalog inspection must not infer")
		return nil, contract.ErrInvalid
	}))
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := planner.bindReporting(context.Background(), req, view)
	if err != nil {
		t.Fatal(err)
	}
	catalog := planner.phaseToolsPrepared(f.id, uuid.NewString(), uuid.NewString(), view, nil, binding)
	var schema json.RawMessage
	for _, tool := range catalog {
		switch tool.Name() {
		case "inspect_inputs", "propose_plan":
			t.Fatal("reporting advertised analysis work", tool.Name())
		case "get_step_result":
			schema = tool.InputSchema()
		}
	}
	if schema == nil {
		t.Fatal("reporting lost its target observation")
	}
	for _, provider := range []bool{false, true} {
		raw := schema
		if provider {
			raw = spark.SanitizeSchemaForOpenAINonStrict(raw)
		}
		for _, target := range []string{req.reportingStepID, f.steps[0].ID, uuid.NewString(), "reporter-1"} {
			if plannerBoundAccepts(t, raw, map[string]any{"step_id": target}) != (target == req.reportingStepID) {
				t.Fatal("reporting observation admitted an unrelated step", provider, target == req.reportingStepID)
			}
		}
	}
	ordinary := plannerBoundSchemas(t, view)
	if ordinary["inspect_inputs"] == nil || !plannerBoundAccepts(t, ordinary["get_step_result"], map[string]any{"step_id": f.steps[0].ID}) {
		t.Fatal("reporting changed ordinary analysis capabilities")
	}
	for _, target := range []string{req.reportingStepID, f.steps[0].ID, uuid.NewString()} {
		acknowledged, authorized, calls := 0, 0, 0
		_, err := plannersdk.RunInteraction(context.Background(), plannersdk.RunRequest{
			Caller: factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				return plannerResponse(t, "get_step_result", map[string]any{"step_id": target}), nil
			}),
			ModelIdentity: "openai/fixture", ContextTokens: 8192, OutputTokens: 1024, MaxSteps: 3, Mode: plannersdk.ModeReporting, Input: `{}`, Tools: catalog,
			Authorize: func(context.Context, string) error { authorized++; return contract.ErrPermission },
			Boundary: func(context.Context) (string, func() error, error) {
				return `{}`, func() error { acknowledged++; return nil }, nil
			},
		})
		want := 0
		if target == req.reportingStepID {
			want = 1
		}
		if err == nil || calls != 1 || acknowledged != want || authorized != want {
			t.Fatal("reporting read bypassed native admission", err, calls, acknowledged, authorized)
		}
	}
}

func TestPlannerReportingWrongDelegationRejectedBeforeAckAndAuthorization(t *testing.T) {
	f, planner, req := plannerReportingFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		t.Fatal("real fixture caller must not infer")
		return nil, contract.ErrInvalid
	}))
	view, _ := f.service.Get(context.Background(), f.id)
	binding, err := planner.bindReporting(context.Background(), req, view)
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []struct {
		name, target string
		version      int64
		valid        bool
	}{
		{"accepted", req.reportingStepID, 2, true},
		{"recon", f.steps[0].ID, 2, false},
		{"foreign", uuid.NewString(), 2, false},
		{"stale_version", req.reportingStepID, 1, false},
		{"future_version", req.reportingStepID, 3, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			authorized, acknowledged, calls := 0, 0, 0
			_, err := plannersdk.RunInteraction(context.Background(), plannersdk.RunRequest{
				Caller: factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
					calls++
					return plannerResponse(t, "delegate_role", map[string]any{"step_id": scenario.target, "plan_version": scenario.version}), nil
				}), ModelIdentity: "openai/fixture", ContextTokens: 8192, OutputTokens: 1024, MaxSteps: 3, Mode: plannersdk.ModeReporting, Input: `{"host_reporting":true}`,
				Tools:     planner.phaseToolsPrepared(f.id, uuid.NewString(), uuid.NewString(), view, nil, binding),
				Authorize: func(context.Context, string) error { authorized++; return contract.ErrPermission },
				Boundary: func(context.Context) (string, func() error, error) {
					return `{}`, func() error { acknowledged++; return nil }, nil
				},
			})
			want := 0
			if scenario.valid {
				want = 1
			}
			if err == nil || calls != 1 || authorized != want || acknowledged != want {
				t.Fatal("bound schema did not precede acknowledgment/authorization", err, calls, authorized, acknowledged)
			}
		})
	}
}

func TestPlannerReportingPurposeIsTaskBoundAndDistinctFromOrdinaryExecution(t *testing.T) {
	var calls atomic.Int32
	var req PlannerRequest
	f, planner, request := plannerReportingFixture(t, factoryCaller(func(_ context.Context, call spark.ChatRequest) (*spark.ChatResponse, error) {
		index := calls.Add(1)
		var initial, boundary struct {
			Goal            string `json:"goal"`
			ReportingStepID string `json:"reporting_step_id"`
		}
		if json.Unmarshal([]byte(call.Messages[1].Content), &initial) != nil || json.Unmarshal([]byte(call.Messages[len(call.Messages)-1].Content), &boundary) != nil {
			return nil, errors.New("missing trusted context")
		}
		if index == 1 {
			if !strings.HasPrefix(call.Messages[0].Content, "FFUUZZ Planner reporting handoff:") || initial.ReportingStepID != req.reportingStepID || boundary.ReportingStepID != req.reportingStepID {
				return nil, errors.New("reporting purpose or accepted target missing")
			}
		} else if !strings.HasPrefix(call.Messages[0].Content, "FFUUZZ Planner after Start:") || initial.ReportingStepID != "" || boundary.ReportingStepID != "" {
			return nil, errors.New("ordinary request acquired host reporting purpose")
		}
		tools := map[string]bool{}
		for _, tool := range call.Tools {
			tools[tool.Name] = true
		}
		if tools["propose_plan"] != (index != 1) || tools["inspect_inputs"] != (index != 1) || tools["finish"] != (index != 1) || !tools["delegate_role"] || !tools["ask_user"] || !tools["get_task_context"] || !tools["get_step_result"] || !tools["request_task_stop"] {
			return nil, errors.New("reporting or ordinary context advertised the wrong phase capabilities")
		}
		return plannerFinish(t, "The host retains completion authority"), nil
	}))
	req = request
	first, err := planner.Run(context.Background(), req)
	if err != nil || first.Status != "failed" || first.Failure == nil || first.Failure.Code != "REPORTING_INCOMPLETE" {
		t.Fatal(first, err)
	}
	preparedCollectorExited(t, f)
	second, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: req.Key})
	if err != nil || second.Status != "completed" || second.TurnID == first.TurnID || calls.Load() != 2 {
		t.Fatal(second, err, calls.Load())
	}
	preparedCollectorExited(t, f)
	duplicate, err := planner.Run(context.Background(), req)
	if err != nil || duplicate.TurnID != first.TurnID || calls.Load() != 2 {
		t.Fatal("reporting observation replayed inference", duplicate, err)
	}
}

func TestPlannerReportingCannotProposePlanBeforeAckOrAuthorization(t *testing.T) {
	f, planner, req := plannerReportingFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		t.Fatal("fixture model must not infer")
		return nil, contract.ErrInvalid
	}))
	view, _ := f.service.Get(context.Background(), f.id)
	binding, err := planner.bindReporting(context.Background(), req, view)
	if err != nil {
		t.Fatal(err)
	}
	catalog := planner.phaseToolsPrepared(f.id, uuid.NewString(), uuid.NewString(), view, nil, binding)
	for _, tool := range catalog {
		if tool.Name() == "propose_plan" {
			t.Fatal("frozen reporting phase advertised plan writing")
		}
	}
	ordinary := plannerBoundSchemas(t, view)
	if ordinary["propose_plan"] == nil {
		t.Fatal("ordinary execution lost replanning")
	}
	steps := []map[string]any{}
	for _, step := range view.Document.Plans[len(view.Document.Plans)-1].Steps {
		steps = append(steps, map[string]any{"id": step.ID, "role": step.Role, "objective": step.Objective, "input": step.Input, "depends_on": step.DependsOn, "required": step.Required})
	}
	arguments := map[string]any{"version": 3, "constraints_ref": view.Document.Task.ApprovedConstraintsRef, "steps": steps}
	if !plannerBoundAccepts(t, ordinary["propose_plan"], arguments) {
		t.Fatal("ordinary replan control is not schema-valid")
	}
	acknowledged, authorized, calls := 0, 0, 0
	_, err = plannersdk.RunInteraction(context.Background(), plannersdk.RunRequest{
		Caller: factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
			calls++
			return plannerResponse(t, "propose_plan", arguments), nil
		}),
		ModelIdentity: "openai/fixture", ContextTokens: 8192, OutputTokens: 1024, MaxSteps: 3, Mode: plannersdk.ModeReporting, Input: `{"host_reporting":true}`, Tools: catalog,
		Authorize: func(context.Context, string) error { authorized++; return nil },
		Boundary: func(context.Context) (string, func() error, error) {
			return `{}`, func() error { acknowledged++; return nil }, nil
		},
	})
	after, readErr := f.service.Get(context.Background(), f.id)
	if err == nil || readErr != nil || calls != 1 || authorized != 0 || acknowledged != 0 || after.Document.Task.PlanVersion != 2 || len(after.Document.Plans) != 2 || after.Document.Task.Usage.Replans != 1 {
		t.Fatal("reporting write escaped capability admission", err, readErr, calls, authorized, acknowledged)
	}
}

func TestPlannerReportingNewGuidanceInvalidatesTargetWithoutAcknowledgingIt(t *testing.T) {
	var f fixture
	var calls atomic.Int32
	f, planner, req := plannerReportingFixture(t, factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("report-concurrent-guidance"), Text: "Inspect new evidence before reporting"}); err != nil {
			return nil, err
		}
		return plannerResponse(t, "get_task_context", map[string]any{}), nil
	}))
	if observed, err := planner.Run(context.Background(), req); (err == nil && (observed.Status != "failed" || observed.Failure == nil)) || calls.Load() != 1 {
		t.Fatal("stale report target continued inference after new guidance", observed, err, calls.Load())
	}
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil || len(view.Document.Messages) != 1 || view.Document.Messages[0].Applied {
		t.Fatal("invalidated report acknowledged unseen user guidance", err)
	}
}

func TestPlannerReportingKeysBindPurposeAndRetainCallerIdentity(t *testing.T) {
	base := PlannerRequest{TaskID: uuid.NewString(), Key: "first", reportingStepID: uuid.NewString(), reportingSourceID: uuid.NewString(), reportingPlanVersion: 2}
	ordinary := PlannerRequest{TaskID: base.TaskID, Key: base.Key}
	otherKey, otherTarget, otherSource, otherVersion := base, base, base, base
	otherKey.Key = "second"
	otherTarget.reportingStepID = uuid.NewString()
	otherSource.reportingSourceID = uuid.NewString()
	otherVersion.reportingPlanVersion++
	seen := map[string]bool{}
	for _, request := range []PlannerRequest{ordinary, base, otherKey, otherTarget, otherSource, otherVersion} {
		key := plannerKey(request)
		if seen[key] || len(key) > 128 {
			t.Fatal("reporting purpose collapsed distinct request identity")
		}
		seen[key] = true
	}
	if plannerKey(ordinary) != "planner-turn:first" {
		t.Fatal("ordinary identity changed")
	}
}

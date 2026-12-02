package autopilot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"ffuuzz/internal/autopilot/contract"
	plannersdk "ffuuzz/internal/autopilot/planner"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/autopilot/recon"
	"ffuuzz/internal/autopilot/roles"
	"github.com/v0lka/sp4rk/tools"
)

type plannerTool struct {
	tools.BaseTool
	run func(context.Context, json.RawMessage) (string, error)
}

func (t *plannerTool) Execute(ctx context.Context, raw json.RawMessage) (tools.ToolResult, error) {
	content, err := t.run(ctx, raw)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, contract.ErrStopped) || errors.Is(err, plannersdk.ErrWaitingUser) {
			return tools.ToolResult{}, public(err)
		}
		failure := roleFailure(err, "failed")
		var sourceRole *planSourceRoleError
		if errors.Is(err, errPlannerNoProgress) {
			failure = &contract.RoleFailure{Code: "NO_PLAN_PROGRESS", Message: plannersdk.NoPlanProgressMessage}
		} else if errors.As(err, &sourceRole) {
			failure = &contract.RoleFailure{Code: "PLAN_SOURCE_ROLE_INVALID", Message: plannersdk.PlanSourceRoleMessage}
		} else if errors.Is(err, contract.ErrConflict) {
			failure = &contract.RoleFailure{Code: "IDENTITY_CONFLICT", Message: "Task state or identity changed"}
		}
		raw, _ := json.Marshal(failure)
		return tools.ToolResult{Content: string(raw), IsError: true}, nil
	}
	return tools.ToolResult{Content: content}, nil
}

func (p *Planner) authorize(ctx context.Context, taskID, name string) error {
	if !policy.HostAllowsTool("planner", name) {
		return public(contract.ErrPermission)
	}
	v, err := p.service.Get(ctx, taskID)
	if err != nil {
		return err
	}
	task := v.Document.Task
	if v.StopRequested || task.State.Terminal() || task.State == contract.Stopping {
		return public(contract.ErrStopped)
	}
	if task.State == contract.WaitingUser || unansweredQuestions(&v.Document) > 0 {
		return public(plannersdk.ErrWaitingUser)
	}
	if name == "delegate_role" && task.State != contract.Running {
		return public(contract.ErrPermission)
	}
	ref := task.ConstraintsRef
	if !task.StartedAt.IsZero() {
		ref = task.ApprovedConstraintsRef
	}
	if ref == "" {
		if name == "get_task_context" || name == "ask_user" || name == "request_task_stop" {
			return nil
		}
		return public(contract.ErrPermission)
	}
	permissions, err := p.service.loadPolicy(ctx, taskID, ref)
	if err != nil {
		return public(err)
	}
	if !permissions.AllowsTool("planner", name) {
		return public(contract.ErrPermission)
	}
	return nil
}

func (p *Planner) taskContext(ctx context.Context, taskID string, offset, limit int) (string, error) {
	if offset < 0 || offset > contract.MaxSteps || limit < 0 || limit > 8 {
		return "", contract.ErrInvalid
	}
	v, err := p.service.Get(ctx, taskID)
	if err != nil {
		return "", err
	}
	return plannerTaskContext(v, offset, limit)
}

func plannerTaskContext(v *contract.View, offset, limit int) (string, error) {
	if v == nil || offset < 0 || offset > contract.MaxSteps || limit < 0 || limit > 8 {
		return "", contract.ErrInvalid
	}
	task := v.Document.Task
	type stepView struct {
		ID        string   `json:"id"`
		Role      string   `json:"role"`
		Objective string   `json:"objective"`
		Status    string   `json:"status"`
		Required  bool     `json:"required"`
		DependsOn []string `json:"depends_on"`
	}
	steps := []stepView{}
	for _, plan := range v.Document.Plans {
		if plan.Version == task.PlanVersion {
			for i, step := range plan.Steps {
				if i >= offset && len(steps) < limit {
					objective := step.Objective
					if len(objective) > 512 {
						objective = "Objective retained in the accepted plan"
					}
					steps = append(steps, stepView{step.ID, step.Role, objective, v.Document.Steps[step.ID].Status, step.Required, step.DependsOn})
				}
			}
		}
	}
	// The mandatory fresh boundary supplies authority before the next model
	// decision. Retain the version of this observed page, without accumulating
	// stale copies of the goal, permissions, limits, candidates or issued IDs.
	projection := struct {
		TaskID        string         `json:"task_id"`
		PlanVersion   int64          `json:"plan_version"`
		Usage         contract.Usage `json:"usage"`
		Steps         []stepView     `json:"steps"`
		Offset        int            `json:"offset"`
		Limit         int            `json:"limit"`
		TaskCompleted bool           `json:"task_completed"`
	}{task.ID, task.PlanVersion, task.Usage, steps, offset, limit, task.State == contract.Completed}
	return plannerOutput(projection)
}

// The current decision boundary supplies selected references, permissions,
// budgets and issued identities before every inference. Keep the immutable
// initial goal without duplicating that entire authority packet in history.
func plannerInitialContext(v *contract.View, reporting ...plannerReportingBinding) (string, error) {
	projection := struct {
		plannerPhaseProjection
		TaskID          string   `json:"task_id"`
		Goal            string   `json:"goal"`
		GoalVersion     int64    `json:"goal_version"`
		ReportingStepID string   `json:"reporting_step_id,omitempty"`
		PlanningMode    string   `json:"planning_mode"`
		AllowedNewRoles []string `json:"allowed_new_roles"`
	}{projectPlannerPhase(v), v.Document.Task.ID, v.Document.Task.Goal, v.Document.Task.GoalVersion, "", plannerModeName(v.Document.Task.PlanningMode), plannerAllowedNewRoles(v.Document.Task.PlanningMode)}
	if len(reporting) > 0 {
		projection.ReportingStepID = reporting[0].stepID
	}
	return plannerOutput(projection)
}

func plannerOutput(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil || len(raw) > 32<<10 {
		return "", contract.ErrLimit
	}
	return string(raw), nil
}
func commandIdentity(turn, name string, raw []byte) string {
	canonical, _ := canonicalJSON(raw)
	sum := sha256.Sum256(canonical)
	return "p:" + turn + ":" + name + ":" + hex.EncodeToString(sum[:16])
}

func (p *Planner) tools(taskID, turn, claim string) []tools.Tool {
	return p.toolsPrepared(taskID, turn, claim, nil)
}

func (p *Planner) toolsPrepared(taskID, turn, claim string, preparation *plannerPreparation) []tools.Tool {
	makeTool := func(name, description string, write bool, schema string, run func(context.Context, json.RawMessage) (string, error)) tools.Tool {
		group := tools.GroupRemoteRead
		if write {
			group = tools.GroupRemoteWrite
		}
		return &plannerTool{BaseTool: tools.BaseTool{ToolName: name, ToolDescription: description, ToolGroup: group, Policy: tools.PolicyAlwaysAllow, Schema: json.RawMessage(schema)}, run: run}
	}
	pageSchema := `{"type":"object","properties":{"offset":{"type":"integer","minimum":0,"maximum":32},"limit":{"type":"integer","minimum":1,"maximum":8}},"additionalProperties":false}`
	stepSchema := `{"type":"object","properties":{"step_id":` + plannerCanonicalIDSchema + `},"required":["step_id"],"additionalProperties":false}`
	return []tools.Tool{
		makeTool("get_task_context", "Read accepted step pages/usage for plan_version; defaults offset=0,limit=8.", false, pageSchema, func(ctx context.Context, raw json.RawMessage) (string, error) {
			args := struct{ Offset, Limit int }{Limit: 8}
			var fields map[string]json.RawMessage
			if json.Unmarshal(raw, &fields) != nil || fields == nil || json.Unmarshal(raw, &args) != nil || args.Limit < 1 {
				return "", contract.ErrInvalid
			}
			for name, value := range fields {
				if (name != "offset" && name != "limit") || string(value) == "null" {
					return "", contract.ErrInvalid
				}
			}
			return p.taskContext(ctx, taskID, args.Offset, args.Limit)
		}),
		makeTool("inspect_inputs", "Read inventory/endpoints. Copy selected schema snapshot_id; offset=0,limit=16, then next_offset.", false, `{"type":"object","properties":{"snapshot_id":`+plannerCanonicalIDSchema+`,"view":{"type":"string","enum":["inventory","endpoints"]},"offset":{"type":"integer","minimum":0,"maximum":512},"limit":{"type":"integer","minimum":1,"maximum":16}},"required":["snapshot_id","view","offset","limit"],"additionalProperties":false}`, func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				SnapshotID string `json:"snapshot_id"`
				View       string `json:"view"`
				Offset     int    `json:"offset"`
				Limit      int    `json:"limit"`
			}
			if json.Unmarshal(raw, &args) != nil {
				return "", contract.ErrInvalid
			}
			v, err := p.service.Get(ctx, taskID)
			if err != nil {
				return "", err
			}
			selected := false
			for _, ref := range v.Document.Task.InputRefs {
				if ref == args.SnapshotID {
					selected = true
				}
			}
			if !selected {
				return "", contract.ErrPermission
			}
			host, err := recon.New(p.service)
			if err != nil {
				return "", err
			}
			input := roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: args.SnapshotID}}}
			ref := v.Document.Task.ConstraintsRef
			if !v.Document.Task.StartedAt.IsZero() {
				ref = v.Document.Task.ApprovedConstraintsRef
			}
			if err := host.CheckScope(ctx, taskID, input, ref); err != nil {
				return "", err
			}
			readers, err := host.Tools(ctx, taskID, input)
			if err != nil {
				return "", err
			}
			name := "inspect_inputs"
			if args.View == "endpoints" {
				name = "get_endpoint_tree"
			}
			page, _ := json.Marshal(map[string]any{"snapshot_id": args.SnapshotID, "offset": args.Offset, "limit": args.Limit})
			for _, reader := range readers {
				if reader.Name() == name {
					result, err := reader.Execute(ctx, page)
					if err != nil {
						return "", err
					}
					return result.Content, nil
				}
			}
			return "", contract.ErrRoleUnavailable
		}),
		makeTool("ask_user", "Ask one question; wait for an answer.", true, `{"type":"object","properties":{"question":{"type":"string","minLength":1,"maxLength":2048}},"required":["question"],"additionalProperties":false}`, func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct{ Question string }
			if json.Unmarshal(raw, &args) != nil {
				return "", contract.ErrInvalid
			}
			r, err := p.service.plannerCommand(ctx, taskID, commandIdentity(turn, "ask", raw), func(cmd Command) (contract.Receipt, error) {
				return p.service.AskQuestion(ctx, MessageRequest{Command: cmd, Text: args.Question})
			})
			if err != nil {
				return "", err
			}
			return plannerOutput(map[string]string{"question_id": r.EntityID, "status": "waiting_user"})
		}),
		makeTool("propose_plan", "Submit {version,constraints_ref,steps:[{id,role,objective,input,depends_on,required}]}; input={input_sources,completion_condition? (Fuzzer only)}. Snapshot source: {kind:snapshot,id:snapshotUUID}. Future result source: {kind:step_result,step_id:producerUUID}, with producerUUID also in depends_on; that result need not exist yet. Triage uses Fuzzer step_result sources, never snapshots. Copy constraints_ref and unused new_step_ids UUIDs; keep unchanged IDs; depends_on:[] if none.", true, plannerPlanSchema, func(ctx context.Context, raw json.RawMessage) (string, error) {
			var plan contract.Plan
			if json.Unmarshal(raw, &plan) != nil {
				return "", contract.ErrInvalid
			}
			var r contract.Receipt
			var err error
			if preparation != nil {
				r, err = preparation.propose(ctx, raw, plan)
			} else {
				r, err = p.service.plannerCommand(ctx, taskID, commandIdentity(turn, "plan", raw), func(cmd Command) (contract.Receipt, error) {
					return p.service.ProposePlan(ctx, PutPlanRequest{Command: cmd, Plan: plan})
				})
			}
			if err != nil {
				return "", err
			}
			view, err := p.service.Get(ctx, taskID)
			if err != nil {
				return "", err
			}
			phase := projectPlannerPhase(view)
			return plannerOutput(struct {
				plannerPhaseProjection
				PlanVersion       int64 `json:"plan_version"`
				Revision          int64 `json:"revision"`
				RequiresUserStart bool  `json:"requires_user_start"`
			}{phase, plan.Version, r.Revision, !phase.StartApproved})
		}),
		makeTool("delegate_role", "Run an accepted step after Start; copy its plan_version and step_id. Observe existing effects.", true, `{"type":"object","properties":{"plan_version":{"type":"integer","minimum":1,"maximum":4},"step_id":`+plannerCanonicalIDSchema+`},"required":["plan_version","step_id"],"additionalProperties":false}`, func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				PlanVersion int64  `json:"plan_version"`
				StepID      string `json:"step_id"`
			}
			if json.Unmarshal(raw, &args) != nil {
				return "", contract.ErrInvalid
			}
			result, err := p.roles.DelegateRole(ctx, DelegateRoleRequest{TaskID: taskID, PlanVersion: args.PlanVersion, StepID: args.StepID})
			if err != nil {
				return "", err
			}
			return plannerOutput(result)
		}),
		makeTool("get_step_result", "Read a committed task-owned step result.", false, stepSchema, func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				StepID string `json:"step_id"`
			}
			if json.Unmarshal(raw, &args) != nil || !validID(args.StepID) {
				return "", contract.ErrInvalid
			}
			v, err := p.service.Get(ctx, taskID)
			if err != nil {
				return "", err
			}
			d, ok := findDelegation(&v.Document, args.StepID)
			if !ok {
				return "", contract.ErrNotFound
			}
			projection := struct {
				Observation DelegationObservation `json:"observation"`
				Result      *contract.RoleResult  `json:"result"`
				DataOmitted bool                  `json:"data_omitted"`
			}{roleObservation(&v.Document, d), d.Result, false}
			out, err := plannerOutput(projection)
			if err == nil {
				return out, nil
			}
			projection.Result = nil
			projection.DataOmitted = true
			return plannerOutput(projection)
		}),
		makeTool("request_task_stop", "Stop this task.", true, `{"type":"object","properties":{},"additionalProperties":false}`, func(ctx context.Context, raw json.RawMessage) (string, error) {
			control, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			result, err := p.service.Stop(control, Command{TaskID: taskID, Key: commandIdentity(turn, "stop", raw)})
			if err != nil {
				return "", err
			}
			return plannerOutput(map[string]bool{"accepted": result.Accepted, "journaled": result.Journaled})
		}),
	}
}

// Pattern enforces the same canonical representation as validID even when a
// JSON Schema consumer treats format as an annotation rather than an assertion.
// The exact lowercase canonical pattern already implies UUID format. Keeping
// a second format assertion repeats it throughout the complete native branches.
const plannerCanonicalIDSchema = `{"type":"string","pattern":"^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"}`

const plannerSnapshotSourceSchema = `{"type":"object","properties":{"kind":{"type":"string","enum":["snapshot"]},"id":` + plannerCanonicalIDSchema + `},"required":["kind","id"],"additionalProperties":false}`
const plannerResultSourceSchema = `{"type":"object","properties":{"kind":{"type":"string","enum":["step_result"]},"step_id":` + plannerCanonicalIDSchema + `},"required":["kind","step_id"],"additionalProperties":false}`
const plannerSourcesSchema = `{"type":"array","minItems":1,"maxItems":64,"uniqueItems":true,"items":{"oneOf":[` + plannerSnapshotSourceSchema + `,` + plannerResultSourceSchema + `]}}`
const plannerReconSourcesSchema = `{"type":"array","minItems":1,"maxItems":64,"uniqueItems":true,"items":{"oneOf":[` + plannerSnapshotSourceSchema + `,` + plannerResultSourceSchema + `]},"contains":` + plannerSnapshotSourceSchema + `}`
const plannerTriageSourcesSchema = `{"type":"array","minItems":1,"maxItems":64,"uniqueItems":true,"items":` + plannerResultSourceSchema + `}`

const plannerReconInputSchema = `{"type":"object","properties":{"input_sources":` + plannerReconSourcesSchema + `},"required":["input_sources"],"additionalProperties":false}`
const plannerTriageInputSchema = `{"type":"object","properties":{"input_sources":` + plannerTriageSourcesSchema + `},"required":["input_sources"],"additionalProperties":false}`
const plannerFuzzerInputSchema = `{"type":"object","properties":{"input_sources":` + plannerSourcesSchema + `,"completion_condition":{"type":"string","enum":["run_terminal","run_started"],"description":"Fuzzer only; omission means run_terminal."}},"required":["input_sources"],"additionalProperties":false}`
const plannerReporterInputSchema = `{"type":"object","properties":{"input_sources":{"type":"array","minItems":1,"maxItems":1,"uniqueItems":true,"items":` + plannerSnapshotSourceSchema + `}},"required":["input_sources"],"additionalProperties":false}`

// Keep every union branch a complete closed step. Native JSON-schema parsers
// may select oneOf before reading sibling properties/required, so factoring
// common constraints onto the union object changes generation and parsing even
// when a full JSON Schema validator accepts the same language.
const plannerStepPrefix = `{"type":"object","properties":{"role":`
const plannerStepIDField = `"id":` + plannerCanonicalIDSchema + `,"objective":`
const plannerStepInput = `,"id":` + plannerCanonicalIDSchema + `,"objective":{"type":"string","minLength":1,"maxLength":4096},"input":`
const plannerStepBodySuffix = `,"depends_on":{"type":"array","maxItems":32,"uniqueItems":true,"items":` + plannerCanonicalIDSchema + `},"required":{"type":"boolean"}},"required":["id","role","objective","input","depends_on","required"],"additionalProperties":false`
const plannerStepSuffix = plannerStepBodySuffix + `}`

const plannerReconStepSchema = plannerStepPrefix + `{"type":"string","enum":["recon"],"description":"Inspect saved input inventory."}` + plannerStepInput + plannerReconInputSchema + plannerStepSuffix
const plannerTriageStepSchema = plannerStepPrefix + `{"type":"string","enum":["triage"],"description":"Assess Fuzzer runs and findings."}` + plannerStepInput + plannerTriageInputSchema + plannerStepSuffix
const plannerFuzzerStepSchema = plannerStepPrefix + `{"type":"string","enum":["fuzzer"],"description":"Run bounded HTTP campaigns."}` + plannerStepInput + plannerFuzzerInputSchema + plannerStepSuffix
const plannerReporterStepSchema = plannerStepPrefix + `{"type":"string","enum":["reporter"]}` + plannerStepInput + plannerReporterInputSchema + plannerStepSuffix

const plannerPlanSchema = `{"type":"object","properties":{"version":{"type":"integer","minimum":1,"maximum":4},"constraints_ref":` + plannerCanonicalIDSchema + `,"steps":{"type":"array","minItems":1,"maxItems":32,"items":{"oneOf":[` + plannerReconStepSchema + `,` + plannerFuzzerStepSchema + `,` + plannerTriageStepSchema + `,` + plannerReporterStepSchema + `]}}},"required":["version","constraints_ref","steps"],"additionalProperties":false}`

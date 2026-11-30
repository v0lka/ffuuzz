package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/autopilot/recon"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
)

type autopilotProductModelMessage struct {
	Role       string `json:"role"`
	Content    string `json:"content"`
	ToolCallID string `json:"tool_call_id"`
	ToolCalls  []struct {
		ID       string `json:"id"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	} `json:"tool_calls"`
}

// Decisions use actual exposed inputs/tool results, never seeded Delegations or
// a fixed global call sequence. A changed host observation fails the fixture.
func autopilotProductMetadataDecision(raw []byte) (responseTool string, responseArgs any, responseErr error) {
	var request struct {
		Messages []autopilotProductModelMessage `json:"messages"`
		Tools    []struct {
			Function struct {
				Name       string          `json:"name"`
				Parameters json.RawMessage `json:"parameters"`
			} `json:"function"`
		} `json:"tools"`
	}
	if json.Unmarshal(raw, &request) != nil {
		return "", nil, errors.New("invalid native model envelope")
	}
	advertised := map[string]bool{}
	parameters := map[string]json.RawMessage{}
	for _, tool := range request.Tools {
		advertised[tool.Function.Name] = true
		parameters[tool.Function.Name] = tool.Function.Parameters
	}
	role := ""
	switch {
	case advertised["get_task_context"]:
		role = "planner"
	case advertised["get_endpoint_tree"]:
		role = "recon"
	case advertised["get_task_report_input"]:
		role = "reporter"
	default:
		return "", nil, errors.New("unexpected role in metadata-only product slice")
	}
	expected := append(policy.ToolNames(role), "finish")
	if role == "reporter" {
		expected = []string{"get_task_report_input", "get_step_result", "finish"}
	}
	if role == "planner" {
		if _, err := autopilotProductCheckPlannerRequest(raw); err != nil {
			return "", nil, err
		}
		var err error
		expected, err = autopilotProductExpectedPlannerCatalog(request.Messages)
		if err != nil {
			return "", nil, err
		}
	}
	for _, name := range expected {
		if !advertised[name] {
			return "", nil, fmt.Errorf("missing %s tool %s", role, name)
		}
		delete(advertised, name)
	}
	if len(advertised) != 0 {
		return "", nil, fmt.Errorf("unexpected %s authority", role)
	}
	if role != "planner" {
		defer func() {
			if responseErr == nil {
				if err := autopilotProductCheckChildFinish(raw, role, responseTool, responseArgs); err != nil {
					responseTool, responseArgs, responseErr = "", nil, err
				}
			}
		}()
	}
	observations, last := autopilotProductToolObservations(request.Messages)
	if role == "planner" {
		return autopilotProductPlannerDecision(observations, last)
	}
	var input roles.Input
	for _, message := range request.Messages {
		if message.Role == "user" && json.Unmarshal(autopilotProductJSON(message.Content), &input) == nil && input.RoleID == role {
			break
		}
	}
	if input.RoleID != role || len(input.Input.Sources) != 1 {
		return "", nil, fmt.Errorf("missing trusted %s input", role)
	}
	if role == "reporter" {
		if last == "" {
			return "get_task_report_input", map[string]int{"offset": 0, "limit": 16}, nil
		}
		if last != "get_task_report_input" {
			return "", nil, errors.New("unexpected Reporter tool result")
		}
		var source struct {
			Summary struct {
				TaskID           string `json:"task_id"`
				SourceRef        string `json:"source_ref"`
				UniqueFindings   *int   `json:"unique_findings"`
				RunCount         *int   `json:"run_count"`
				AttemptCount     *int   `json:"attempt_count"`
				ManifestComplete bool   `json:"manifest_complete"`
				CountsExact      bool   `json:"counts_exact"`
			} `json:"summary"`
		}
		if json.Unmarshal(observations[last], &source) != nil || source.Summary.TaskID != input.TaskID || source.Summary.SourceRef != input.Input.Sources[0].ID || source.Summary.UniqueFindings == nil || *source.Summary.UniqueFindings != 0 || source.Summary.RunCount == nil || *source.Summary.RunCount != 0 || source.Summary.AttemptCount == nil || *source.Summary.AttemptCount != 0 || !source.Summary.ManifestComplete || !source.Summary.CountsExact {
			return "", nil, errors.New("Reporter did not observe a zero-findings source")
		}
		return autopilotProductRoleFinish("Saved metadata was inspected. No target requests were sent and no target findings were produced.", roles.ReporterData{PriorityFindingIDs: []string{}, Recommendations: []roles.Recommendation{}})
	}
	snapshot := input.Input.Sources[0].ID
	if last == "" {
		arguments, err := autopilotProductReconReadArguments(parameters["inspect_inputs"], snapshot, 16)
		return "inspect_inputs", arguments, err
	}
	if last == "inspect_inputs" {
		arguments, err := autopilotProductReconReadArguments(parameters["get_endpoint_tree"], snapshot, 16)
		return "get_endpoint_tree", arguments, err
	}
	if last != "get_endpoint_tree" {
		return "", nil, errors.New("unexpected Recon tool result")
	}
	var endpoints struct {
		Items []recon.Operation `json:"items"`
	}
	if json.Unmarshal(observations[last], &endpoints) != nil || len(endpoints.Items) != 1 || !endpoints.Items[0].Usable || len(endpoints.Items[0].ExchangeRefs) != 1 {
		return "", nil, errors.New("selected saved operation is missing")
	}
	operation := endpoints.Items[0]
	return autopilotProductRoleFinish("The selected saved GET operation has usable metadata; active checks were not requested.", roles.ReconData{OperationRefs: []string{operation.ID}, ExchangeRefs: operation.ExchangeRefs, SetupDependencies: []roles.SetupDependency{}, Coverage: roles.Coverage{UsableOperationRefs: []string{operation.ID}, MissingInputs: []string{}}})
}

func autopilotProductPlannerDecision(observations map[string]json.RawMessage, last string) (string, any, error) {
	contextRequest := map[string]int{"offset": 0, "limit": 8}
	if last == "" {
		return autopilotProductPlannerFirstDecision(observations, true)
	}
	if last == "delegate_role" {
		return "get_task_context", contextRequest, nil
	}
	if last == "propose_plan" {
		if err := autopilotProductValidatePlanFollowup(observations[last]); err != nil {
			return "", nil, err
		}
		return "finish", map[string]string{"answer": "The updated saved metadata inspection plan is retained."}, nil
	}
	if last != "get_task_context" {
		return "", nil, errors.New("unexpected Planner tool result")
	}
	task, current, phase, err := autopilotProductPlannerContext(observations)
	if err != nil {
		return "", nil, err
	}
	boundary := observations[autopilotProductPlannerBoundaryKey]
	if *task.PlanVersion == 0 {
		issued, err := autopilotProductNewStepIDs(boundary, 1)
		if err != nil {
			return "", nil, err
		}
		stepID := issued[0]
		return "propose_plan", map[string]any{"version": 1, "constraints_ref": current.ConstraintsRef, "steps": []any{map[string]any{"id": stepID, "role": "recon", "objective": "Inspect the selected immutable saved HTTP metadata without target requests", "input": map[string]any{"input_sources": []any{map[string]string{"kind": "snapshot", "id": current.InputRefs[0]}}}, "depends_on": []string{}, "required": true}}}, nil
	}
	if current.State == contract.Ready && phase.Phase == "awaiting_user_start" {
		return "finish", map[string]string{"answer": "Waiting for explicit user Start."}, nil
	}
	if current.State != contract.Running || !phase.StartApproved {
		return "", nil, fmt.Errorf("unexpected task state %s", current.State)
	}
	for _, step := range *task.Steps {
		if step.Status == "pending" {
			if step.Role != "recon" && step.Role != "reporter" {
				return "", nil, errors.New("active role appeared in metadata-only plan")
			}
			id, parseErr := uuid.Parse(step.ID)
			if parseErr != nil || id.String() != step.ID {
				return "", nil, errors.New("saved metadata step identity is invalid")
			}
			return "delegate_role", map[string]any{"plan_version": *task.PlanVersion, "step_id": step.ID}, nil
		}
		if step.Status != "completed" && (step.Role != "reporter" || step.Status != "partial") {
			return "", nil, fmt.Errorf("unexpected step status %s", step.Status)
		}
	}
	if current.Execution == nil || current.Execution.PlanStepCount == nil || *current.Execution.PlanStepCount != len(*task.Steps) {
		return "", nil, errors.New("saved metadata step page is incomplete")
	}
	return "finish", map[string]string{"answer": "Saved analysis is complete; the application may publish its factual report."}, nil
}

// Successful pre-Start proposal hands control back to the host. If this fixture
// is asked for a follow-up model finish, the product has repeated inference it
// no longer needs. Post-Start replanning retains the strict native finish path.
func autopilotProductValidatePlanFollowup(raw json.RawMessage) error {
	var reply struct {
		Phase             string `json:"phase"`
		StartApproved     *bool  `json:"start_approved"`
		ExecutionAllowed  *bool  `json:"execution_allowed"`
		RequiresUserStart *bool  `json:"requires_user_start"`
	}
	if json.Unmarshal(raw, &reply) != nil || reply.RequiresUserStart == nil || reply.StartApproved == nil || reply.ExecutionAllowed == nil {
		return errors.New("accepted plan reply is missing its explicit host phase")
	}
	if *reply.RequiresUserStart {
		return errors.New("pre-Start plan commit requested an unnecessary model finish instead of host PlanPrepared")
	}
	if reply.Phase != "executing" || !*reply.StartApproved || !*reply.ExecutionAllowed {
		return errors.New("post-Start plan follow-up has no execution authority")
	}
	return nil
}

func autopilotProductRoleFinish(summary string, data any) (string, any, error) {
	encoded, err := json.Marshal(data)
	if err != nil {
		return "", nil, err
	}
	if _, ok := data.(roles.FuzzerData); ok {
		var wire map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &wire); err != nil {
			return "", nil, err
		}
		wire["background_operation_refs"] = wire["operation_refs"]
		delete(wire, "operation_refs")
		encoded, err = json.Marshal(wire)
		if err != nil {
			return "", nil, err
		}
	}
	return "finish", contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: summary, Data: encoded, Limitations: []string{}, Questions: []string{}}, nil
}

func autopilotProductToolObservations(messages []autopilotProductModelMessage) (map[string]json.RawMessage, string) {
	callNames := map[string]string{}
	observations := map[string]json.RawMessage{}
	last := ""
	for _, message := range messages {
		for _, call := range message.ToolCalls {
			callNames[call.ID] = call.Function.Name
		}
		if message.Role == "tool" {
			name := callNames[message.ToolCallID]
			if name != "" {
				observations[name], last = autopilotProductJSON(message.Content), name
			}
		}
	}
	// Keep the latest trusted host boundary separate from tool observations.
	// Finding reuses the same Planner fixture, so all product models exercise
	// this real native context without adding an alternate execution adapter.
	if content, found := autopilotProductLatestPlannerBoundary(messages); found {
		observations[autopilotProductPlannerBoundaryKey] = autopilotProductJSON(content)
	}
	return observations, last
}

// Native injection defense wraps untrusted observations in text delimiters.
func autopilotProductJSON(content string) json.RawMessage {
	start, end := strings.IndexByte(content, '{'), strings.LastIndexByte(content, '}')
	if start < 0 || end < start {
		return nil
	}
	return json.RawMessage(content[start : end+1])
}

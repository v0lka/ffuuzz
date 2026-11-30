package cli

import (
	"encoding/json"
	"errors"
	"fmt"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/autopilot/roles"
)

// The controlled model consumes the real native SDK envelope and host results.
// It supplies finite tool selections; no test-side execution adapter is injected.
func autopilotProductHTTPDecision(raw []byte) (responseTool string, responseArgs any, responseErr error) {
	var request struct {
		Messages []autopilotProductModelMessage `json:"messages"`
		Tools    []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	if json.Unmarshal(raw, &request) != nil {
		return "", nil, errors.New("invalid HTTP product model envelope")
	}
	advertised := map[string]bool{}
	for _, tool := range request.Tools {
		advertised[tool.Function.Name] = true
	}
	role := ""
	switch {
	case advertised["get_task_context"]:
		role = "planner"
	case advertised["get_endpoint_tree"]:
		role = "recon"
	case advertised["get_mutation_catalog"]:
		role = "fuzzer"
	case advertised["get_task_report_input"]:
		role = "reporter"
	case advertised["list_findings"]:
		role = "triage"
	default:
		return "", nil, errors.New("unexpected role in HTTP product flow")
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
	if role == "triage" {
		// This fixture selects an exact empty run. There are no legal finding
		// or attempt identities, so the host exposes only the list and finish.
		expected = []string{"list_findings", "finish"}
	}
	for _, name := range expected {
		if !advertised[name] {
			return "", nil, fmt.Errorf("missing %s tool %s", role, name)
		}
		delete(advertised, name)
	}
	if len(advertised) != 0 {
		return "", nil, fmt.Errorf("unexpected %s authority: %v", role, advertised)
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
		return autopilotProductHTTPPlanner(observations, last)
	}
	if role == "recon" {
		return autopilotProductMetadataDecision(raw)
	}
	var input roles.Input
	for _, message := range request.Messages {
		if message.Role == "user" && json.Unmarshal(autopilotProductJSON(message.Content), &input) == nil && input.RoleID == role {
			break
		}
	}
	if input.RoleID != role || len(input.Input.Sources) != 1 {
		return "", nil, fmt.Errorf("missing %s source", role)
	}
	switch role {
	case "fuzzer":
		return autopilotProductHTTPFuzzer(observations, last)
	case "triage":
		if last == "" {
			return "list_findings", map[string]int{"offset": 0, "limit": 16}, nil
		}
		var page struct {
			FindingRefs     []string `json:"finding_refs"`
			RunRefs         []string `json:"run_refs"`
			More, Truncated bool
		}
		if last != "list_findings" || json.Unmarshal(observations[last], &page) != nil || page.FindingRefs == nil || len(page.FindingRefs) != 0 || len(page.RunRefs) != 1 || page.More || page.Truncated {
			return "", nil, errors.New("Triage did not observe the exact empty run")
		}
		return autopilotProductRoleFinish("The selected finished run has no findings to assess or reproduce.", roles.TriageData{FindingRefs: []string{}, EvidenceRefs: []string{}, AttemptRefs: []string{}, Assessments: []roles.Assessment{}})
	case "reporter":
		if last == "" {
			return "get_task_report_input", map[string]int{"offset": 0, "limit": 16}, nil
		}
		var source struct {
			Summary struct {
				TaskID           string `json:"task_id"`
				SourceRef        string `json:"source_ref"`
				RunCount         int    `json:"run_count"`
				AttemptCount     int    `json:"attempt_count"`
				UniqueFindings   int    `json:"unique_findings"`
				RawFindings      int64  `json:"raw_findings"`
				ManifestComplete bool   `json:"manifest_complete"`
				CountsExact      bool   `json:"counts_exact"`
				GapCount         int    `json:"gap_count"`
			} `json:"summary"`
		}
		if last != "get_task_report_input" || json.Unmarshal(observations[last], &source) != nil || source.Summary.TaskID != input.TaskID || source.Summary.SourceRef != input.Input.Sources[0].ID || source.Summary.RunCount != 1 || source.Summary.AttemptCount != 0 || source.Summary.UniqueFindings != 0 || source.Summary.RawFindings != 0 || !source.Summary.ManifestComplete || !source.Summary.CountsExact || source.Summary.GapCount != 0 {
			return "", nil, errors.New("Reporter did not observe the completed zero-findings HTTP run")
		}
		return autopilotProductRoleFinish("The selected local HTTP run finished with zero findings; its saved run statistics and accounting describe the completed coverage.", roles.ReporterData{PriorityFindingIDs: []string{}, Recommendations: []roles.Recommendation{}})
	}
	return "", nil, errors.New("unhandled HTTP product role")
}

func autopilotProductHTTPPlanner(observations map[string]json.RawMessage, last string) (string, any, error) {
	if last == "" {
		return autopilotProductPlannerFirstDecision(observations, false)
	}
	if last == "delegate_role" {
		return "get_task_context", map[string]int{"offset": 0, "limit": 8}, nil
	}
	if last == "propose_plan" {
		if err := autopilotProductValidatePlanFollowup(observations[last]); err != nil {
			return "", nil, err
		}
		return "finish", map[string]string{"answer": "The updated finite local HTTP plan is retained."}, nil
	}
	if last != "get_task_context" {
		return "", nil, errors.New("unexpected HTTP Planner observation")
	}
	task, current, phase, err := autopilotProductPlannerContext(observations)
	if err != nil {
		return "", nil, err
	}
	if *task.PlanVersion == 0 {
		ids := map[string]string{}
		issued, err := autopilotProductNewStepIDs(observations[autopilotProductPlannerBoundaryKey], 3)
		if err != nil {
			return "", nil, err
		}
		for index, role := range []string{"recon", "fuzzer", "triage"} {
			ids[role] = issued[index]
		}
		step := func(role, objective, dependency string) map[string]any {
			source := map[string]string{"kind": "snapshot", "id": current.InputRefs[0]}
			deps := []string{}
			if dependency != "" {
				source = map[string]string{"kind": "step_result", "step_id": ids[dependency]}
				deps = append(deps, ids[dependency])
			}
			input := map[string]any{"input_sources": []any{source}}
			if role == "fuzzer" {
				input["completion_condition"] = "run_terminal"
			}
			return map[string]any{"id": ids[role], "role": role, "objective": objective, "input": input, "depends_on": deps, "required": true}
		}
		return "propose_plan", map[string]any{"version": 1, "constraints_ref": current.ConstraintsRef, "steps": []any{step("recon", "Inspect the selected immutable local HTTP input", ""), step("fuzzer", "Run one finite existing-engine check of the selected local HTTP operation", "recon"), step("triage", "Assess every finding associated with that exact completed run", "fuzzer")}}, nil
	}
	if current.State == contract.Ready && phase.Phase == "awaiting_user_start" {
		return "finish", map[string]string{"answer": "Waiting for explicit user Start of this local HTTP plan."}, nil
	}
	if current.State != contract.Running || !phase.StartApproved {
		return "", nil, fmt.Errorf("unexpected HTTP task state %s", current.State)
	}
	for _, step := range *task.Steps {
		if step.Status == "pending" {
			return "delegate_role", map[string]any{"plan_version": *task.PlanVersion, "step_id": step.ID}, nil
		}
		if step.Status != "completed" {
			return "", nil, fmt.Errorf("unexpected HTTP step status %s", step.Status)
		}
	}
	if current.Execution == nil || current.Execution.PlanStepCount == nil || *current.Execution.PlanStepCount != len(*task.Steps) {
		return "", nil, errors.New("HTTP step page is incomplete")
	}
	return "finish", map[string]string{"answer": "The finite local HTTP work is complete; publish the retained facts."}, nil
}

func autopilotProductHTTPFuzzer(observations map[string]json.RawMessage, last string) (string, any, error) {
	switch last {
	case "":
		return "get_mutation_catalog", map[string]int{"offset": 0, "limit": 4}, nil
	case "get_mutation_catalog":
		var catalog struct {
			Input autopilot.FuzzerInputInfo `json:"input"`
		}
		if json.Unmarshal(observations[last], &catalog) != nil || len(catalog.Input.OperationRefs) != 1 || len(catalog.Input.Operations) != 1 || len(catalog.Input.MutationCatalog["params"]) == 0 {
			return "", nil, errors.New("Fuzzer did not receive the selected engine operation")
		}
		return "validate_campaign_draft", autopilot.FuzzerDraftRequest{OperationRefs: catalog.Input.OperationRefs, MaxTests: 1, Workers: 1, RPS: 5, DurationSeconds: 5, MutationCategories: []string{"params"}}, nil
	case "validate_campaign_draft":
		var draft struct {
			Valid bool `json:"valid"`
		}
		if json.Unmarshal(observations[last], &draft) != nil || !draft.Valid {
			return "", nil, errors.New("HTTP draft was rejected")
		}
		return "create_campaign", map[string]any{}, nil
	case "create_campaign":
		return "start_campaign", map[string]any{}, nil
	case "start_campaign":
		return "wait_campaign_run", map[string]any{}, nil
	case "wait_campaign_run":
		var view struct {
			Run autopilot.FuzzerRun `json:"run"`
		}
		if json.Unmarshal(observations[last], &view) != nil || view.Run.Status != "FINISHED" || !view.Run.Started || view.Run.TestsDone < 0 || view.Run.TestsDone > 1 || view.Run.FindingsN != 0 {
			return "", nil, errors.New("exact local HTTP run did not finish cleanly")
		}
		return "list_findings", map[string]int{"offset": 0, "limit": 16}, nil
	case "list_findings":
		var page autopilot.FuzzerFindingPage
		var created, started autopilot.FuzzerOperation
		var view struct {
			Run autopilot.FuzzerRun `json:"run"`
		}
		if json.Unmarshal(observations[last], &page) != nil || page.FindingRefs == nil || len(page.FindingRefs) != 0 || page.More || json.Unmarshal(observations["create_campaign"], &created) != nil || json.Unmarshal(observations["start_campaign"], &started) != nil || json.Unmarshal(observations["wait_campaign_run"], &view) != nil || created.ID == "" || started.ID == "" || started.RunID != view.Run.ID || started.CampaignID != view.Run.CampaignID {
			return "", nil, errors.New("Fuzzer exact run identities or empty findings were not retained")
		}
		return autopilotProductRoleFinish("The exact selected local HTTP run finished with zero findings.", roles.FuzzerData{OperationRefs: []string{created.ID, started.ID}, CampaignRefs: []string{view.Run.CampaignID}, RunRefs: []string{view.Run.ID}, StatisticsRefs: []string{view.Run.ID}, FindingRefs: []string{}, CompletionCondition: "run_terminal", PendingObservation: false})
	}
	return "", nil, errors.New("unexpected Fuzzer observation")
}

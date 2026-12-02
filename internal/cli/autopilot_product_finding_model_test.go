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

func autopilotProductFindingDecision(raw []byte) (responseTool string, responseArgs any, responseErr error) {
	var request struct {
		Messages []autopilotProductModelMessage `json:"messages"`
		Tools    []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	if json.Unmarshal(raw, &request) != nil {
		return "", nil, errors.New("invalid finding product model envelope")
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
	case advertised["reproduce_finding"]:
		role = "triage"
	default:
		return "", nil, errors.New("unexpected role in finding product flow")
	}
	expected := append(policy.ToolNames(role), "finish")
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
		return autopilotProductHTTPPlanner(observations, last)
	}
	if role == "recon" {
		return autopilotProductMetadataDecision(raw)
	}
	if role == "fuzzer" {
		return autopilotProductFindingFuzzer(observations, last)
	}
	if role == "triage" {
		return autopilotProductFindingTriage(observations, last)
	}
	return autopilotProductFindingReporter(observations, last)
}

func autopilotProductFindingFuzzer(observations map[string]json.RawMessage, last string) (string, any, error) {
	switch last {
	case "get_mutation_catalog":
		var catalog struct {
			Input autopilot.FuzzerInputInfo `json:"input"`
		}
		if json.Unmarshal(observations[last], &catalog) != nil || len(catalog.Input.OperationRefs) != 1 {
			return "", nil, errors.New("missing bounded finding operation")
		}
		return "validate_campaign_draft", autopilot.FuzzerDraftRequest{OperationRefs: catalog.Input.OperationRefs, MaxTests: 32, Workers: 1, RPS: 20, DurationSeconds: 10, MutationCategories: []string{"params"}}, nil
	case "wait_campaign_run":
		var view struct {
			Run autopilot.FuzzerRun `json:"run"`
		}
		if json.Unmarshal(observations[last], &view) != nil || view.Run.Status != "FINISHED" || !view.Run.Started || view.Run.FindingsN < 1 || view.Run.TestsDone < 1 || view.Run.TestsDone > 32 {
			return "", nil, errors.New("bounded finding run did not complete")
		}
		return "list_findings", map[string]int{"offset": 0, "limit": 16}, nil
	case "list_findings":
		var page autopilot.FuzzerFindingPage
		var created, started autopilot.FuzzerOperation
		var view struct {
			Run autopilot.FuzzerRun `json:"run"`
		}
		if json.Unmarshal(observations[last], &page) != nil || len(page.FindingRefs) != 1 || page.More || json.Unmarshal(observations["create_campaign"], &created) != nil || json.Unmarshal(observations["start_campaign"], &started) != nil || json.Unmarshal(observations["wait_campaign_run"], &view) != nil || created.ID == "" || started.ID == "" || started.RunID != view.Run.ID {
			return "", nil, errors.New("bounded finding run identities changed")
		}
		return autopilotProductRoleFinish("The selected local run finished and retained its single synthetic finding.", roles.FuzzerData{OperationRefs: []string{created.ID, started.ID}, CampaignRefs: []string{view.Run.CampaignID}, RunRefs: []string{view.Run.ID}, StatisticsRefs: []string{view.Run.ID}, FindingRefs: page.FindingRefs, CompletionCondition: "run_terminal", PendingObservation: false})
	default:
		return autopilotProductHTTPFuzzer(observations, last)
	}
}

type autopilotProductFindingPage struct {
	FindingRefs []string `json:"finding_refs"`
	RunRefs     []string `json:"run_refs"`
	More        bool     `json:"more"`
	Truncated   bool     `json:"truncated"`
}

func autopilotProductFindingTriage(observations map[string]json.RawMessage, last string) (string, any, error) {
	if last == "" {
		return "list_findings", map[string]int{"offset": 0, "limit": 16}, nil
	}
	var page autopilotProductFindingPage
	if json.Unmarshal(observations["list_findings"], &page) != nil || len(page.FindingRefs) != 1 || len(page.RunRefs) != 1 || page.More || page.Truncated {
		return "", nil, errors.New("Triage requires one exact local finding")
	}
	finding, run := page.FindingRefs[0], page.RunRefs[0]
	if last == "list_findings" {
		return "get_finding_detail", map[string]string{"finding_ref": finding}, nil
	}
	if last == "get_finding_detail" {
		return "get_finding_evidence", map[string]string{"finding_ref": finding}, nil
	}
	var evidence autopilot.TriageFindingEvidence
	if json.Unmarshal(observations["get_finding_evidence"], &evidence) != nil || evidence.FindingRef != finding || len(evidence.RunRefs) != 1 || evidence.RunRefs[0] != run || evidence.EvidenceRef == "" || evidence.State != "ready" {
		return "", nil, errors.New("Triage did not receive ready immutable evidence")
	}
	if last == "get_finding_evidence" || last == "wait_reproduction_attempt" {
		return "reproduce_finding", map[string]any{"finding_ref": finding, "run_ref": run, "runs": 3}, nil
	}
	var attempt triageAttemptToolObservation
	if json.Unmarshal(observations["reproduce_finding"], &attempt) != nil || attempt.AttemptRef == "" || attempt.FindingRef != finding || attempt.RunRef != run || attempt.EvidenceRef != evidence.EvidenceRef {
		return "", nil, errors.New("managed attempt lost its source identity")
	}
	if last == "reproduce_finding" {
		if observations["wait_reproduction_attempt"] == nil {
			return "wait_reproduction_attempt", map[string]any{"attempt_ref": attempt.AttemptRef, "wait_ms": 5000}, nil
		}
		return "get_reproduction_attempt", map[string]string{"attempt_ref": attempt.AttemptRef}, nil
	}
	var terminal triageAttemptToolObservation
	if last != "get_reproduction_attempt" || json.Unmarshal(observations[last], &terminal) != nil || terminal.AttemptRef != attempt.AttemptRef || terminal.State != contract.AttemptCompleted || terminal.Result.Verdict != "reproduced" || terminal.Result.CompletedRuns != 3 || terminal.Result.MatchedRuns != 3 || terminal.Result.HealthyControls != 6 {
		return "", nil, errors.New("managed comparison did not retain reproduced measurements")
	}
	return autopilotProductRoleFinish("The single synthetic finding was reproduced in three managed comparisons with six healthy controls.", roles.TriageData{FindingRefs: []string{finding}, EvidenceRefs: []string{evidence.EvidenceRef}, AttemptRefs: []string{attempt.AttemptRef}, Assessments: []roles.Assessment{{FindingRef: finding, EvidenceRefs: []string{evidence.EvidenceRef}, Interpretation: "The saved managed comparison reports reproduced; these are synthetic fixture observations."}}})
}

func autopilotProductFindingReporter(observations map[string]json.RawMessage, last string) (string, any, error) {
	if last == "" {
		return "get_task_report_input", map[string]int{"offset": 0, "limit": 16}, nil
	}
	var source struct {
		Summary struct {
			RunCount         int  `json:"run_count"`
			AttemptCount     int  `json:"attempt_count"`
			UniqueFindings   int  `json:"unique_findings"`
			ManifestComplete bool `json:"manifest_complete"`
			CountsExact      bool `json:"counts_exact"`
			GapCount         int  `json:"gap_count"`
		} `json:"summary"`
		Findings []struct {
			FindingRef string `json:"finding_ref"`
		} `json:"findings"`
	}
	if json.Unmarshal(observations["get_task_report_input"], &source) != nil || source.Summary.RunCount != 1 || source.Summary.AttemptCount != 1 || source.Summary.UniqueFindings != 1 || !source.Summary.ManifestComplete || !source.Summary.CountsExact || source.Summary.GapCount != 0 || len(source.Findings) != 1 {
		return "", nil, errors.New("Reporter did not observe complete finding/attempt coverage")
	}
	finding := source.Findings[0].FindingRef
	if last == "get_task_report_input" {
		return "get_finding_detail", map[string]string{"finding_ref": finding}, nil
	}
	var detail struct {
		FindingRef string                   `json:"finding_ref"`
		Runs       []contract.ReportRun     `json:"runs"`
		Attempts   []contract.ReportAttempt `json:"attempts"`
	}
	if last != "get_finding_detail" || json.Unmarshal(observations[last], &detail) != nil || detail.FindingRef != finding || len(detail.Runs) != 1 || len(detail.Attempts) != 1 || detail.Attempts[0].Result.Verdict != "reproduced" {
		return "", nil, errors.New("Reporter did not receive captured exact run and managed attempt")
	}
	return autopilotProductRoleFinish("The completed local fixture run retained one finding and its managed reproduced result. The complete manifest and comparison measurements are saved.", roles.ReporterData{PriorityFindingIDs: []string{finding}, Recommendations: []roles.Recommendation{{FindingID: finding, Category: "manual_review", Comment: "Review the synthetic fixture finding together with the saved controlled comparison measurements."}}})
}

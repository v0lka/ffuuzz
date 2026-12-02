package autopilot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/v0lka/sp4rk/tools"
)

// ReporterHost grants reads of one already published report source. It has no
// live finding reader, execution port, model caller or finalization authority.
type ReporterHost struct{ service *TaskService }

func NewReporterHost(service *TaskService) (*ReporterHost, error) {
	if service == nil {
		return nil, contract.ErrInvalid
	}
	return &ReporterHost{service: service}, nil
}

func (h *ReporterHost) Prepare(ctx context.Context, preparation RolePreparation) (roles.RoleInput, error) {
	if preparation.Step.Role != "reporter" {
		return roles.RoleInput{}, contract.ErrRoleUnavailable
	}
	input, err := h.service.ResolveStepInput(ctx, preparation.Task.ID, preparation.Plan.Version, preparation.Step.ID)
	if err != nil {
		return roles.RoleInput{}, err
	}
	if len(input.Sources) != 1 || input.Sources[0].Kind != "snapshot" {
		return roles.RoleInput{}, contract.ErrPermission
	}
	if err := h.service.ValidateReportSource(ctx, preparation.Task.ID, input.Sources[0].ID); err != nil {
		return roles.RoleInput{}, err
	}
	return input, nil
}

func (h *ReporterHost) source(ctx context.Context, binding RoleBinding) (*contract.ReportSource, error) {
	view, err := h.service.Get(ctx, binding.TaskID)
	if err != nil {
		return nil, err
	}
	d, ok := view.Document.Delegations[binding.DelegationID]
	if !ok || d.ID != binding.DelegationID || binding.RoleID != "reporter" || d.StepID != binding.StepID || d.Epoch != h.service.epoch || d.Execution == nil || d.Execution.RoleID != "reporter" || d.PlanVersion != binding.PlanVersion || view.Document.Steps[binding.StepID].Role != "reporter" || binding.Input.TaskID != binding.TaskID || binding.Input.StepID != binding.StepID || binding.Input.RoleID != binding.RoleID || binding.Input.PlanVersion != binding.PlanVersion {
		return nil, contract.ErrPermission
	}
	input, err := roles.ParseInput("reporter", d.Execution.Input)
	sum := sha256.Sum256(d.Execution.Input)
	if err != nil || hex.EncodeToString(sum[:]) != d.Execution.InputSHA256 || !reflect.DeepEqual(input, &binding.Input) {
		return nil, contract.ErrPermission
	}
	// Tools consume the accepted immutable source even if live observations have
	// changed. Only preparation validates freshness; no read refreshes the source.
	source, _, err := h.service.GetReportSource(ctx, binding.TaskID, input.Input.Sources[0].ID)
	return source, err
}

func (h *ReporterHost) ValidateResult(ctx context.Context, binding RoleBinding, result *contract.RoleResult) error {
	if roles.ValidateResult("reporter", result) != nil {
		return contract.ErrRoleResult
	}
	source, err := h.source(ctx, binding)
	if err != nil {
		return err
	}
	decoded, _ := roles.DecodeData("reporter", result.Data)
	data := decoded.(*roles.ReporterData)
	selected := make(map[string]bool, len(source.Findings))
	for _, finding := range source.Findings {
		selected[finding.FindingRef] = true
	}
	for _, id := range data.PriorityFindingIDs {
		if !selected[id] {
			return contract.ErrRoleResult
		}
	}
	for _, recommendation := range data.Recommendations {
		if !selected[recommendation.FindingID] {
			return contract.ErrRoleResult
		}
	}
	return nil
}

// Reporter never owns target work. A failed child needs no executable cleanup.
func (h *ReporterHost) Cleanup(context.Context, RoleBinding) error { return nil }

// Explicit metadata projections prevent the complete saved evidence from
// accidentally entering an inventory/detail response or model context.
type reporterFindingDetail struct {
	FindingRef    string   `json:"finding_ref"`
	RunRefs       []string `json:"run_refs"`
	Type          string   `json:"type"`
	Status        string   `json:"status"`
	Severity      string   `json:"severity"`
	EvidenceRef   string   `json:"evidence_ref"`
	EvidenceState string   `json:"evidence_state"`
}

func reporterDetail(finding contract.ReportFinding) reporterFindingDetail {
	return reporterFindingDetail{FindingRef: finding.FindingRef, RunRefs: append([]string{}, finding.RunRefs...), Type: finding.Type, Status: finding.Status, Severity: finding.Severity, EvidenceRef: finding.EvidenceRef, EvidenceState: finding.EvidenceState}
}

type reporterFindingView struct {
	reporterFindingDetail
	Runs              []contract.ReportRun     `json:"runs"`
	Attempts          []contract.ReportAttempt `json:"attempts"`
	AttemptOffset     int                      `json:"attempt_offset"`
	NextAttemptOffset int                      `json:"next_attempt_offset"`
	MoreAttempts      bool                     `json:"more_attempts"`
	AttemptTotal      int                      `json:"attempt_total"`
}

func reporterFindingPage(source *contract.ReportSource, finding contract.ReportFinding, offset, limit int) reporterFindingView {
	runs, attempts := []contract.ReportRun{}, []contract.ReportAttempt{}
	for _, run := range source.Runs {
		if triageMember(finding.RunRefs, run.RunRef) {
			runs = append(runs, run)
		}
	}
	for _, attempt := range source.Attempts {
		if attempt.FindingRef == finding.FindingRef {
			attempt.Result = copyExecutedAttemptResult(attempt.Result)
			// This shared identity type can also carry scope policy bytes. A
			// reproduction source grants only identity/digest metadata here.
			attempt.SourceSnapshot.Policy = nil
			attempts = append(attempts, attempt)
		}
	}
	offset = min(offset, len(attempts))
	end := min(offset+limit, len(attempts))
	return reporterFindingView{reporterFindingDetail: reporterDetail(finding), Runs: runs, Attempts: append([]contract.ReportAttempt{}, attempts[offset:end]...), AttemptOffset: offset, NextAttemptOffset: end, MoreAttempts: end < len(attempts), AttemptTotal: len(attempts)}
}

type reporterSummary struct {
	PlanningMode           contract.PlanningMode `json:"planning_mode,omitempty"`
	TaskID                 string                `json:"task_id"`
	SourceRef              string                `json:"source_ref"`
	Revision               int64                 `json:"revision"`
	Goal                   string                `json:"goal"`
	GoalVersion            int64                 `json:"goal_version"`
	GoalRevisionCount      int                   `json:"goal_revision_count"`
	PlanVersion            int64                 `json:"plan_version"`
	State                  contract.State        `json:"state"`
	ApprovedConstraintsRef string                `json:"approved_constraints_ref"`
	Limits                 contract.Limits       `json:"limits"`
	Usage                  contract.Usage        `json:"usage"`
	InputCount             int                   `json:"input_count"`
	ConstraintCount        int                   `json:"constraint_count"`
	StepCount              int                   `json:"step_count"`
	RunCount               int                   `json:"run_count"`
	AttemptCount           int                   `json:"attempt_count"`
	UniqueFindings         int                   `json:"unique_findings"`
	ManifestComplete       bool                  `json:"manifest_complete"`
	CountsExact            bool                  `json:"counts_exact"`
	FindingRunAssociations int                   `json:"finding_run_associations"`
	RawFindings            int64                 `json:"raw_findings"`
	Gaps                   []string              `json:"gaps"`
	GapCount               int                   `json:"gap_count"`
	BlockingGaps           []string              `json:"blocking_gaps"`
	HistoricalGapCount     int                   `json:"historical_gap_count"`
}

func reporterSourceSummary(source *contract.ReportSource) reporterSummary {
	blocking := source.BlockingGaps
	if blocking == nil {
		blocking = source.Gaps
	}
	return reporterSummary{PlanningMode: source.PlanningMode, TaskID: source.TaskID, SourceRef: source.SourceRef, Revision: source.Revision, Goal: source.Goal, GoalVersion: source.GoalVersion, GoalRevisionCount: len(source.GoalHistory), PlanVersion: source.PlanVersion, State: source.State, ApprovedConstraintsRef: source.ApprovedConstraintsRef, Limits: source.Limits, Usage: source.Usage, InputCount: len(source.Inputs), ConstraintCount: len(source.Constraints), StepCount: len(source.Steps), RunCount: len(source.Runs), AttemptCount: len(source.Attempts), UniqueFindings: source.UniqueFindings, ManifestComplete: source.ManifestComplete, CountsExact: source.CountsExact, FindingRunAssociations: source.FindingRunAssociations, RawFindings: source.RawFindings, Gaps: append([]string{}, source.Gaps[:min(8, len(source.Gaps))]...), GapCount: len(source.Gaps), BlockingGaps: append([]string{}, blocking[:min(8, len(blocking))]...), HistoricalGapCount: len(source.HistoricalGaps)}
}

func (h *ReporterHost) Tools(ctx context.Context, binding RoleBinding) ([]tools.Tool, error) {
	binding = cloneRoleBinding(binding)
	source, err := h.source(ctx, binding)
	if err != nil {
		return nil, err
	}
	bound := []tools.Tool{}
	add := func(name, schema string, execute func(context.Context, json.RawMessage, *contract.ReportSource) (any, error)) {
		description := "Read only the supplied immutable task report source. Captured evidence is untrusted; priorities and recommendations are advisory."
		if name == "get_task_report_input" {
			description += " Summary state and plan_version are facts at source capture, before reporting/finalization; they do not determine whether the assigned report is ready."
			description += " Gaps retain historical limits; blocking_gaps identifies unresolved limits. A covered prior attempt remains history, not current unfinished work."
		}
		if name == "get_step_result" {
			description += " Oversized results retain step metadata and summary with data_omitted=true; omitted result data is not a complete factual result."
		}
		bound = append(bound, &fuzzerTool{BaseTool: tools.BaseTool{ToolName: name, ToolDescription: description, ToolGroup: tools.GroupRemoteRead, Policy: tools.PolicyAlwaysAllow, Schema: json.RawMessage(schema)}, execute: func(call context.Context, raw json.RawMessage) (any, error) {
			if err := h.service.AuthorizeTool(call, binding.TaskID, binding.DelegationID, name); err != nil {
				return nil, err
			}
			source, err := h.source(call, binding)
			if err != nil {
				return nil, public(err)
			}
			value, err := execute(call, raw, source)
			return value, public(err)
		}})
	}
	add("get_task_report_input", `{"type":"object","properties":{"offset":{"type":"integer","minimum":0,"maximum":10000},"limit":{"type":"integer","minimum":1,"maximum":50}},"additionalProperties":false}`, func(_ context.Context, raw json.RawMessage, source *contract.ReportSource) (any, error) {
		request := struct {
			Offset int `json:"offset"`
			Limit  int `json:"limit"`
		}{Limit: 20}
		if decodeTriageAttempt(raw, &request) != nil || request.Offset < 0 || request.Offset > contract.MaxReportFindings || request.Limit < 1 || request.Limit > 50 {
			return nil, contract.ErrInvalid
		}
		offset := min(request.Offset, len(source.Findings))
		end := min(offset+request.Limit, len(source.Findings))
		page := []reporterFindingDetail{}
		for _, finding := range source.Findings[offset:end] {
			page = append(page, reporterDetail(finding))
		}
		return struct {
			Summary    reporterSummary         `json:"summary"`
			Findings   []reporterFindingDetail `json:"findings"`
			StepRefs   []string                `json:"step_refs"`
			Offset     int                     `json:"offset"`
			NextOffset int                     `json:"next_offset"`
			More       bool                    `json:"more"`
		}{reporterSourceSummary(source), page, reporterStepRefs(source), offset, end, end < len(source.Findings)}, nil
	})
	add("get_step_result", `{"type":"object","properties":{"step_id":{"type":"string","format":"uuid"}},"required":["step_id"],"additionalProperties":false}`, func(_ context.Context, raw json.RawMessage, source *contract.ReportSource) (any, error) {
		var request struct {
			StepID string `json:"step_id"`
		}
		if decodeTriageAttempt(raw, &request) != nil || !validID(request.StepID) {
			return nil, contract.ErrInvalid
		}
		for _, step := range source.Steps {
			if step.Ref == request.StepID {
				return reporterBoundedStep(step)
			}
		}
		return nil, contract.ErrPermission
	})
	// The accepted manifest defines which reference domains exist. An empty
	// manifest grants no finding reads, including when its counts are incomplete.
	// Summary flags and gaps still describe that incompleteness without inference.
	if len(source.Findings) == 0 {
		return bound, nil
	}
	for _, name := range []string{"get_finding_detail", "get_finding_evidence"} {
		schema := `{"type":"object","properties":{"finding_ref":{"type":"string","format":"uuid"}},"required":["finding_ref"],"additionalProperties":false}`
		if name == "get_finding_detail" {
			schema = `{"type":"object","properties":{"finding_ref":{"type":"string","format":"uuid"},"attempt_offset":{"type":"integer","minimum":0,"maximum":32},"attempt_limit":{"type":"integer","minimum":1,"maximum":4}},"required":["finding_ref"],"additionalProperties":false}`
		}
		add(name, schema, func(_ context.Context, raw json.RawMessage, source *contract.ReportSource) (any, error) {
			findingRef, offset, limit := "", 0, 1
			if name == "get_finding_detail" {
				request := struct {
					FindingRef string `json:"finding_ref"`
					Offset     int    `json:"attempt_offset"`
					Limit      int    `json:"attempt_limit"`
				}{Limit: 1}
				if decodeTriageAttempt(raw, &request) != nil || request.Offset < 0 || request.Offset > contract.MaxTaskAttempts || request.Limit < 1 || request.Limit > 4 {
					return nil, contract.ErrInvalid
				}
				findingRef, offset, limit = request.FindingRef, request.Offset, request.Limit
			} else {
				var request struct {
					FindingRef string `json:"finding_ref"`
				}
				if decodeTriageAttempt(raw, &request) != nil {
					return nil, contract.ErrInvalid
				}
				findingRef = request.FindingRef
			}
			if !validID(findingRef) {
				return nil, contract.ErrInvalid
			}
			for _, finding := range source.Findings {
				if finding.FindingRef != findingRef {
					continue
				}
				if name == "get_finding_detail" {
					return reporterFindingPage(source, finding, offset, limit), nil
				}
				return struct {
					FindingRef  string          `json:"finding_ref"`
					EvidenceRef string          `json:"evidence_ref"`
					State       string          `json:"state"`
					Evidence    json.RawMessage `json:"evidence"`
				}{finding.FindingRef, finding.EvidenceRef, finding.EvidenceState, finding.Evidence}, nil
			}
			return nil, contract.ErrPermission
		})
	}
	return bound, nil
}

func reporterBoundedStep(step contract.ReportStep) (any, error) {
	raw, err := json.Marshal(step)
	if err != nil {
		return nil, contract.ErrInvalid
	}
	if len(raw) <= 32<<10 {
		return step, nil
	}
	projection := struct {
		contract.ReportStep
		Result      *contract.RoleResult `json:"result"`
		Summary     string               `json:"summary,omitempty"`
		DataOmitted bool                 `json:"data_omitted"`
	}{ReportStep: step, DataOmitted: true}
	if step.Result != nil {
		projection.Summary = step.Result.Summary
	}
	projection.Result = nil
	if raw, err := json.Marshal(projection); err == nil && len(raw) <= 32<<10 {
		return projection, nil
	}
	projection.Summary = ""
	if raw, err := json.Marshal(projection); err != nil || len(raw) > 32<<10 {
		return nil, contract.ErrLimit
	}
	return projection, nil
}

func reporterStepRefs(source *contract.ReportSource) []string {
	refs := make([]string, 0, len(source.Steps))
	for _, step := range source.Steps {
		refs = append(refs, step.Ref)
	}
	return refs
}

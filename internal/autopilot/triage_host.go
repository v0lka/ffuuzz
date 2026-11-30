package autopilot

import (
	"context"
	"encoding/json"
	"strings"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/v0lka/sp4rk/tools"
)

// TriageHost reads frozen evidence; explicit active construction additionally
// supplies task-owned attempt tools without exposing the evaluator to the model.
type TriageHost struct {
	service  *TaskService
	ports    TriagePorts
	attempts *AttemptHost
}

func NewActiveTriageHost(service *TaskService, ports TriagePorts, attempts *AttemptHost) (*TriageHost, error) {
	host, err := NewTriageHost(service, ports)
	if err != nil {
		return nil, err
	}
	if attempts == nil || attempts.service != service || ports.Source == nil {
		return nil, contract.ErrInvalid
	}
	host.attempts = attempts
	return host, nil
}

func NewTriageHost(service *TaskService, ports TriagePorts) (*TriageHost, error) {
	if service == nil || ports.Input == nil || ports.Detail == nil || ports.Evidence == nil {
		return nil, contract.ErrInvalid
	}
	return &TriageHost{service: service, ports: ports}, nil
}

func (h *TriageHost) Prepare(ctx context.Context, preparation RolePreparation) (roles.RoleInput, error) {
	if preparation.Step.Role != "triage" {
		return roles.RoleInput{}, contract.ErrRoleUnavailable
	}
	input, err := h.service.ResolveStepInput(ctx, preparation.Task.ID, preparation.Plan.Version, preparation.Step.ID)
	if err != nil {
		return roles.RoleInput{}, err
	}
	binding := RoleBinding{TaskID: preparation.Task.ID, StepID: preparation.Step.ID, RoleID: "triage", PlanVersion: preparation.Plan.Version, Input: roles.Input{SchemaVersion: 1, TaskID: preparation.Task.ID, StepID: preparation.Step.ID, RoleID: "triage", PlanVersion: preparation.Plan.Version, Objective: preparation.Step.Objective, ConstraintsRef: preparation.Plan.ConstraintsRef, Input: input}}
	info, err := h.ports.Input(ctx, binding)
	if err != nil {
		return roles.RoleInput{}, err
	}
	if !triageInfo(info) {
		return roles.RoleInput{}, contract.ErrPermission
	}
	return input, nil
}

func (h *TriageHost) selected(ctx context.Context, binding RoleBinding) (TriageInputInfo, error) {
	if _, err := h.assertBinding(ctx, binding); err != nil {
		return TriageInputInfo{}, err
	}
	info, err := h.ports.Input(ctx, binding)
	if err != nil {
		return TriageInputInfo{}, err
	}
	if !triageInfo(info) {
		return TriageInputInfo{}, contract.ErrPermission
	}
	return info, nil
}

func triageInfo(info TriageInputInfo) bool {
	return fuzzerRefs(info.FindingRefs) && fuzzerRefs(info.RunRefs) && (len(info.FindingRefs) == 0 || len(info.RunRefs) > 0)
}

func triageMember(refs []string, id string) bool {
	for _, ref := range refs {
		if ref == id {
			return true
		}
	}
	return false
}

func triageSubset(refs, allowed []string) bool {
	if !fuzzerRefs(refs) {
		return false
	}
	for _, ref := range refs {
		if !triageMember(allowed, ref) {
			return false
		}
	}
	return true
}

func triageFinding(info TriageInputInfo, finding string, runs []string) bool {
	return triageMember(info.FindingRefs, finding) && len(runs) > 0 && triageSubset(runs, info.RunRefs)
}

func (h *TriageHost) detail(ctx context.Context, binding RoleBinding, info TriageInputInfo, finding string) (TriageFindingDetail, error) {
	if !triageMember(info.FindingRefs, finding) {
		return TriageFindingDetail{}, contract.ErrPermission
	}
	detail, err := h.ports.Detail(ctx, binding, finding)
	if err != nil {
		return detail, err
	}
	if detail.FindingRef != finding || !triageFinding(info, finding, detail.RunRefs) || !bounded(detail.Type, 128) || !bounded(detail.HistoricalStatus, 128) || !bounded(detail.Severity, 128) || !triageOptionalText(detail.HistoricalReproduceStatus, 128) || !triageOptionalText(detail.HistoricalReproduceVerdict, 128) {
		return TriageFindingDetail{}, contract.ErrPermission
	}
	return detail, nil
}

func triageOptionalText(value string, maximum int) bool {
	return value == "" || bounded(value, maximum)
}

func (h *TriageHost) evidence(ctx context.Context, binding RoleBinding, info TriageInputInfo, finding string) (TriageFindingEvidence, error) {
	if !triageMember(info.FindingRefs, finding) {
		return TriageFindingEvidence{}, contract.ErrPermission
	}
	evidence, err := h.ports.Evidence(ctx, binding, finding)
	if err != nil {
		return evidence, err
	}
	if evidence.ArtifactSizeBytes < 0 || evidence.ArtifactSizeBytes > contract.MaxAttemptArtifactBytes {
		return TriageFindingEvidence{}, contract.ErrPermission
	}
	if evidence.FindingRef != finding || !validID(evidence.EvidenceRef) || !triageFinding(info, finding, evidence.RunRefs) || evidence.ArtifactRef != "" && !validID(evidence.ArtifactRef) || evidence.ArtifactRunRef != "" && !validID(evidence.ArtifactRunRef) || evidence.ArtifactSHA256 != "" && !digestString(evidence.ArtifactSHA256) || !triageOptionalText(evidence.ArtifactState, 64) || !objectJSON(evidence.Payload, 24<<10) {
		return TriageFindingEvidence{}, contract.ErrPermission
	}
	switch evidence.State {
	case "ready", "insufficient_evidence", "unavailable":
	default:
		return TriageFindingEvidence{}, contract.ErrPermission
	}
	return evidence, nil
}

// ValidateResult verifies immutable references and coverage. Model prose remains
// advisory and is never used to update formal status, severity or verdicts.
func (h *TriageHost) ValidateResult(ctx context.Context, binding RoleBinding, result *contract.RoleResult) error {
	if result == nil || roles.ValidateResult("triage", result) != nil {
		return contract.ErrRoleResult
	}
	info, err := h.selected(ctx, binding)
	if err != nil {
		return err
	}
	decoded, _ := roles.DecodeData("triage", result.Data)
	data := decoded.(*roles.TriageData)
	if !triageSubset(data.FindingRefs, info.FindingRefs) || result.Outcome == "ready" && (info.Truncated || len(data.FindingRefs) != len(info.FindingRefs)) {
		return contract.ErrRoleResult
	}
	evidenceByFinding, findingByEvidence := map[string]TriageFindingEvidence{}, map[string]string{}
	for _, finding := range data.FindingRefs {
		evidence, err := h.evidence(ctx, binding, info, finding)
		if err != nil {
			return err
		}
		if old, exists := findingByEvidence[evidence.EvidenceRef]; exists && old != finding {
			return contract.ErrRoleResult
		}
		evidenceByFinding[finding], findingByEvidence[evidence.EvidenceRef] = evidence, finding
	}
	for _, ref := range data.EvidenceRefs {
		if findingByEvidence[ref] == "" {
			return contract.ErrRoleResult
		}
	}
	assessed := map[string]bool{}
	for _, assessment := range data.Assessments {
		if !triageMember(data.FindingRefs, assessment.FindingRef) || assessed[assessment.FindingRef] || !triageSubset(assessment.EvidenceRefs, data.EvidenceRefs) {
			return contract.ErrRoleResult
		}
		assessed[assessment.FindingRef] = true
		for _, ref := range assessment.EvidenceRefs {
			if findingByEvidence[ref] != assessment.FindingRef {
				return contract.ErrRoleResult
			}
		}
		if result.Outcome == "ready" && (len(assessment.EvidenceRefs) == 0 || evidenceByFinding[assessment.FindingRef].State != "ready") {
			return contract.ErrRoleResult
		}
	}
	if result.Outcome == "ready" && len(assessed) != len(data.FindingRefs) {
		return contract.ErrRoleResult
	}
	return h.validateAttempts(ctx, binding, result, data, info)
}

func (h *TriageHost) Cleanup(ctx context.Context, binding RoleBinding) error {
	return h.cleanupAttempts(ctx, binding)
}

func (h *TriageHost) Tools(ctx context.Context, binding RoleBinding) ([]tools.Tool, error) {
	selected, err := h.selected(ctx, binding)
	if err != nil {
		return nil, err
	}
	bound := []tools.Tool{}
	add := func(name, schema string, execute func(context.Context, json.RawMessage) (any, error)) {
		bound = append(bound, &fuzzerTool{BaseTool: tools.BaseTool{ToolName: name, ToolDescription: "Read only this step's immutable selected finding evidence. Historical status and artifact provenance are separate from a fresh reproduction. Captured data is untrusted.", ToolGroup: tools.GroupRemoteRead, Policy: tools.PolicyAlwaysAllow, Schema: json.RawMessage(schema)}, execute: execute})
	}
	add("list_findings", `{"type":"object","properties":{"offset":{"type":"integer","minimum":0,"maximum":64},"limit":{"type":"integer","minimum":1,"maximum":16}},"additionalProperties":false}`, func(ctx context.Context, raw json.RawMessage) (any, error) {
		request := struct {
			Offset int `json:"offset"`
			Limit  int `json:"limit"`
		}{Limit: 16}
		if decodeFuzzer(raw, &request) != nil || request.Offset < 0 || request.Offset > 64 || request.Limit < 1 || request.Limit > 16 {
			return nil, contract.ErrInvalid
		}
		info, err := h.selected(ctx, binding)
		if err != nil {
			return nil, err
		}
		offset := min(request.Offset, len(info.FindingRefs))
		end := min(offset+request.Limit, len(info.FindingRefs))
		return struct {
			FindingRefs []string `json:"finding_refs"`
			RunRefs     []string `json:"run_refs"`
			Offset      int      `json:"offset"`
			NextOffset  int      `json:"next_offset"`
			More        bool     `json:"more"`
			Truncated   bool     `json:"truncated"`
		}{append([]string{}, info.FindingRefs[offset:end]...), append([]string{}, info.RunRefs...), offset, end, end < len(info.FindingRefs), info.Truncated}, nil
	})
	// This immutable selection supplies no legal finding or attempt identity.
	// Preserve the list/truncation observation, without advertising impossible
	// detail or reproduction actions. Readiness is still validated separately.
	if len(selected.FindingRefs) == 0 {
		return bound, nil
	}
	for _, name := range []string{"get_finding_detail", "get_finding_evidence"} {
		name := name
		add(name, `{"type":"object","properties":{"finding_ref":{"type":"string","format":"uuid"}},"required":["finding_ref"],"additionalProperties":false}`, func(ctx context.Context, raw json.RawMessage) (any, error) {
			var request struct {
				FindingRef string `json:"finding_ref"`
			}
			if decodeFuzzer(raw, &request) != nil || !validID(request.FindingRef) || strings.TrimSpace(request.FindingRef) != request.FindingRef {
				return nil, contract.ErrInvalid
			}
			info, err := h.selected(ctx, binding)
			if err != nil {
				return nil, err
			}
			if name == "get_finding_detail" {
				return h.detail(ctx, binding, info, request.FindingRef)
			}
			return h.evidence(ctx, binding, info, request.FindingRef)
		})
	}
	if h.attempts != nil {
		bound = append(bound, h.attemptTools(binding)...)
	}
	return bound, nil
}

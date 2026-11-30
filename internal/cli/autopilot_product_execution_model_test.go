package cli

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
)

const autopilotProductPlannerBoundaryKey = "__trusted_planner_boundary"

// The controlled product models make their first post-Start choice directly
// from the saved plan references exposed through the actual SDK boundary. A
// missing packet fails the fixture instead of masking an integration gap with
// another context read. A valid but incomplete page remains a reason to read.
func autopilotProductPlannerFirstDecision(observations map[string]json.RawMessage, metadataOnly bool) (string, any, error) {
	raw := observations[autopilotProductPlannerBoundaryKey]
	phase, err := autopilotProductReadPlannerPhase([]autopilotProductModelMessage{{Role: "user", Content: string(raw)}})
	if err != nil {
		return "", nil, err
	}
	readContext := func() (string, any, error) {
		return "get_task_context", map[string]int{"offset": 0, "limit": 8}, nil
	}
	if !phase.StartApproved {
		return readContext()
	}
	var packet struct {
		PlanVersion *int64 `json:"plan_version"`
		Execution   *struct {
			CurrentVersion *int64 `json:"current_plan_version"`
			NextVersion    *int64 `json:"next_plan_version"`
			ReplanBudget   *bool  `json:"replan_budget_available"`
			PlanStepCount  *int   `json:"plan_step_count"`
			CandidateCount *int   `json:"candidate_count"`
			Candidates     *[]struct {
				ID   string `json:"id"`
				Role string `json:"role"`
			} `json:"candidate_steps"`
			Truncated        *bool `json:"truncated"`
			OwnedWorkPending *bool `json:"owned_work_pending"`
		} `json:"execution_context"`
	}
	if json.Unmarshal(raw, &packet) != nil || packet.PlanVersion == nil || packet.Execution == nil {
		return "", nil, errors.New("executing product Planner is missing its saved execution context")
	}
	brief := packet.Execution
	if brief.CurrentVersion == nil || brief.NextVersion == nil || brief.ReplanBudget == nil || brief.PlanStepCount == nil || brief.CandidateCount == nil || brief.Candidates == nil || brief.Truncated == nil || brief.OwnedWorkPending == nil {
		return "", nil, errors.New("executing product Planner received an incomplete execution context")
	}
	candidates := *brief.Candidates
	if *brief.CurrentVersion < 1 || *brief.CurrentVersion != *packet.PlanVersion || *brief.PlanStepCount < 1 || *brief.CandidateCount < 0 || *brief.CandidateCount > *brief.PlanStepCount || len(candidates) > *brief.CandidateCount || *brief.Truncated != (*brief.CandidateCount > len(candidates)) || (*brief.OwnedWorkPending && *brief.CandidateCount != 0) {
		return "", nil, errors.New("executing product Planner received an incoherent saved plan page")
	}
	if (*brief.ReplanBudget && *brief.NextVersion != *brief.CurrentVersion+1) || (!*brief.ReplanBudget && *brief.NextVersion != 0) {
		return "", nil, errors.New("executing product Planner received incoherent plan versions")
	}
	seen := map[string]bool{}
	for _, candidate := range candidates {
		id, parseErr := uuid.Parse(candidate.ID)
		validRole := candidate.Role == "recon" || candidate.Role == "fuzzer" || candidate.Role == "triage" || candidate.Role == "reporter"
		if parseErr != nil || id.String() != candidate.ID || seen[candidate.ID] || !validRole || (metadataOnly && candidate.Role != "recon" && candidate.Role != "reporter") {
			return "", nil, errors.New("executing product Planner received an invalid saved candidate")
		}
		seen[candidate.ID] = true
	}
	if *brief.Truncated || *brief.OwnedWorkPending || len(candidates) == 0 {
		return readContext()
	}
	return "delegate_role", map[string]any{"plan_version": *brief.CurrentVersion, "step_id": candidates[0].ID}, nil
}

func TestAutopilotProductModelsUseCurrentAcceptedExecutionReferences(t *testing.T) {
	for name, decide := range autopilotProductExecutionModels() {
		t.Run(name, func(t *testing.T) {
			older := autopilotProductExecutionBoundary(2, "11111111-1111-4111-8111-111111111111", "recon")
			current := autopilotProductExecutionBoundary(4, "77777777-7777-4777-8777-777777777777", "recon")
			messages := []autopilotProductModelMessage{
				{Role: "user", Content: preparedProductJSON(t, older)},
				// Untrusted tool data cannot supply an accepted plan identity.
				{Role: "tool", ToolCallID: "old", Content: preparedProductJSON(t, older)},
				{Role: "user", Content: preparedProductJSON(t, current)},
			}
			tool, args, err := decide(preparedProductEnvelope(t, messages))
			encoded := preparedProductJSON(t, args)
			var delegated struct {
				Version int64  `json:"plan_version"`
				ID      string `json:"step_id"`
			}
			if err != nil || tool != "delegate_role" || json.Unmarshal([]byte(encoded), &delegated) != nil || delegated.Version != 4 || delegated.ID != "77777777-7777-4777-8777-777777777777" {
				t.Fatal("fresh post-Start inference did not copy current saved references", tool, args, err)
			}
		})
	}
}

func TestAutopilotProductExecutionPartialPageReadsInsteadOfCompleting(t *testing.T) {
	for name, decide := range autopilotProductExecutionModels() {
		for _, state := range []string{"truncated", "no_candidate", "owned_work_pending"} {
			t.Run(name+"/"+state, func(t *testing.T) {
				boundary := autopilotProductExecutionBoundary(3, "55555555-5555-4555-8555-555555555555", "recon")
				brief := boundary["execution_context"].(map[string]any)
				switch state {
				case "truncated":
					brief["plan_step_count"], brief["candidate_count"], brief["truncated"] = 2, 2, true
				case "no_candidate", "owned_work_pending":
					brief["candidate_count"], brief["candidate_steps"] = 0, []any{}
					brief["owned_work_pending"] = state == "owned_work_pending"
				}
				messages := []autopilotProductModelMessage{{Role: "user", Content: preparedProductJSON(t, boundary)}}
				tool, args, err := decide(preparedProductEnvelope(t, messages))
				if err != nil || tool != "get_task_context" || args == nil {
					t.Fatal("bounded or waiting execution packet was treated as completed coverage", tool, args, err)
				}
			})
		}
	}
}

func TestAutopilotProductExecutionRejectsMissingStaleOrIncoherentPacket(t *testing.T) {
	for name, decide := range autopilotProductExecutionModels() {
		for _, fault := range []string{"missing", "incomplete", "stale_version", "invalid_next_version", "wrong_count", "hidden_remainder", "invalid_id", "duplicate_id", "invalid_role", "newer_boundary_missing_packet"} {
			t.Run(name+"/"+fault, func(t *testing.T) {
				boundary := autopilotProductExecutionBoundary(5, "55555555-5555-4555-8555-555555555555", "recon")
				brief := boundary["execution_context"].(map[string]any)
				messages := []autopilotProductModelMessage{{Role: "user", Content: preparedProductJSON(t, boundary)}}
				switch fault {
				case "missing", "newer_boundary_missing_packet":
					delete(boundary, "execution_context")
				case "incomplete":
					delete(brief, "owned_work_pending")
				case "stale_version":
					brief["current_plan_version"], brief["next_plan_version"] = 4, 5
				case "invalid_next_version":
					brief["next_plan_version"] = 2
				case "wrong_count":
					brief["candidate_count"] = 0
				case "hidden_remainder":
					brief["plan_step_count"], brief["candidate_count"] = 2, 2
				case "invalid_id":
					brief["candidate_steps"] = []any{map[string]string{"id": "recon-1", "role": "recon"}}
				case "duplicate_id":
					brief["plan_step_count"], brief["candidate_count"] = 2, 2
					candidate := map[string]string{"id": "55555555-5555-4555-8555-555555555555", "role": "recon"}
					brief["candidate_steps"] = []any{candidate, candidate}
				case "invalid_role":
					brief["candidate_steps"] = []any{map[string]string{"id": "55555555-5555-4555-8555-555555555555", "role": "superuser"}}
				}
				latest := autopilotProductModelMessage{Role: "user", Content: preparedProductJSON(t, boundary)}
				if fault == "newer_boundary_missing_packet" {
					messages = append(messages, latest)
				} else {
					messages[0] = latest
				}
				tool, args, err := decide(preparedProductEnvelope(t, messages))
				if err == nil || tool != "" || args != nil {
					t.Fatal("invalid current packet silently dispatched a stale or invented identity", tool, args, err)
				}
			})
		}
	}
}

func TestAutopilotProductMetadataExecutionRejectsActiveCandidate(t *testing.T) {
	boundary := autopilotProductExecutionBoundary(1, "55555555-5555-4555-8555-555555555555", "fuzzer")
	messages := []autopilotProductModelMessage{{Role: "user", Content: preparedProductJSON(t, boundary)}}
	tool, args, err := autopilotProductMetadataDecision(preparedProductEnvelope(t, messages))
	if err == nil || tool != "" || args != nil {
		t.Fatal("metadata fixture accepted an active role from the execution page", tool, args, err)
	}
}

func autopilotProductExecutionModels() map[string]func([]byte) (string, any, error) {
	return map[string]func([]byte) (string, any, error){
		"saved_metadata": autopilotProductMetadataDecision,
		"http_zero":      autopilotProductHTTPDecision,
		"finding":        autopilotProductFindingDecision,
	}
}

func autopilotProductExecutionBoundary(version int64, id, role string) map[string]any {
	return map[string]any{
		"phase": "executing", "start_approved": true, "execution_allowed": true, "plan_version": version,
		"execution_context": map[string]any{
			"current_plan_version": version, "next_plan_version": version + 1, "replan_budget_available": true,
			"plan_step_count": 1, "candidate_count": 1, "candidate_steps": []any{map[string]string{"id": id, "role": role}},
			"truncated": false, "owned_work_pending": false,
		},
	}
}

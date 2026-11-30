package db

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// These projections read identities from already accepted task records. The
// application owns strict model-wire parsing. SQL rechecks bounded identity
// fields and their exact persisted input digest without depending on role
// implementations, prompts, SDK types or execution capabilities.
type storedAttemptTriageInput struct {
	SchemaVersion  int    `json:"schema_version"`
	TaskID         string `json:"task_id"`
	StepID         string `json:"step_id"`
	PlanVersion    int64  `json:"plan_version"`
	RoleID         string `json:"role_id"`
	Objective      string `json:"objective"`
	ConstraintsRef string `json:"constraints_ref"`
	Input          struct {
		Sources []struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"sources"`
	} `json:"input"`
}

func attemptStoredTriageAuthority(raw []byte) (storedAttemptTriageInput, bool) {
	var input storedAttemptTriageInput
	if len(raw) == 0 || len(raw) > 32<<10 || !utf8.Valid(raw) || json.Unmarshal(raw, &input) != nil || input.SchemaVersion != 1 || input.RoleID != "triage" || input.PlanVersion < 1 || !autopilotID(input.TaskID) || !autopilotID(input.StepID) || !autopilotID(input.ConstraintsRef) || len(input.Objective) > 4096 || strings.TrimSpace(input.Objective) == "" || len(input.Input.Sources) == 0 || len(input.Input.Sources) > 64 {
		return input, false
	}
	seen := map[string]bool{}
	for _, source := range input.Input.Sources {
		key := source.Kind + ":" + source.ID
		if source.Kind != "snapshot" && source.Kind != "step_result" || !autopilotID(source.ID) || seen[key] {
			return input, false
		}
		seen[key] = true
	}
	return input, true
}

type storedAttemptFuzzerResult struct {
	OperationRefs       []string `json:"operation_refs"`
	CampaignRefs        []string `json:"campaign_refs"`
	RunRefs             []string `json:"run_refs"`
	StatisticsRefs      []string `json:"statistics_refs"`
	FindingRefs         []string `json:"finding_refs"`
	CompletionCondition string   `json:"completion_condition"`
	PendingObservation  bool     `json:"pending_observation"`
}

func attemptStoredFuzzerAuthority(raw []byte) (storedAttemptFuzzerResult, bool) {
	var result storedAttemptFuzzerResult
	if len(raw) == 0 || len(raw) > 32<<10 || !utf8.Valid(raw) || json.Unmarshal(raw, &result) != nil || result.CompletionCondition != "run_terminal" && result.CompletionCondition != "run_started" || result.PendingObservation != (result.CompletionCondition == "run_started") {
		return result, false
	}
	for _, refs := range [][]string{result.OperationRefs, result.CampaignRefs, result.RunRefs, result.StatisticsRefs, result.FindingRefs} {
		if refs == nil || len(refs) > 64 {
			return result, false
		}
		seen := map[string]bool{}
		for _, id := range refs {
			if !autopilotID(id) || seen[id] {
				return result, false
			}
			seen[id] = true
		}
	}
	return result, true
}

package planner

import (
	"crypto/sha256"
	"encoding/json"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
)

// NoReadProgressMessage is fixed host guidance, separate from retained evidence.
const NoReadProgressMessage = "This committed step result has not changed. Choose useful accepted work or different evidence; ask_user or finish if blocked. Another unchanged terminal read without new task facts ends this interaction."

type plannerReadObservation struct {
	result [32]byte
	count  int
}

// Only an exact terminal step-result read is eligible. Other reads, pagination
// and live work retain their ordinary contracts and the overall decision cap.
type plannerReadProgress struct {
	known, ownedWorkPending bool
	facts                   [32]byte
	reads                   map[string]plannerReadObservation
	guidance                map[string]bool
	correctionPending       bool
}

type plannerReadCandidate struct {
	ID   string `json:"id"`
	Role string `json:"role"`
}

type plannerReadFailure struct {
	ID             string `json:"id"`
	Role           string `json:"role"`
	Status         string `json:"status"`
	FailureCode    string `json:"failure_code"`
	CleanupPending bool   `json:"cleanup_pending"`
}

// Exclude accounting, spare identities, next-version hints and truncation
// flags. None is evidence that retained work or its committed result changed.
type plannerReadExecution struct {
	CurrentPlanVersion int64                  `json:"current_plan_version"`
	PlanStepCount      int                    `json:"plan_step_count"`
	CandidateCount     int                    `json:"candidate_count"`
	CandidateSteps     []plannerReadCandidate `json:"candidate_steps"`
	OwnedWorkPending   *bool                  `json:"owned_work_pending"`
	FailedStepCount    int                    `json:"failed_step_count"`
	FailedSteps        []plannerReadFailure   `json:"failed_steps"`
}

func (p *plannerReadProgress) boundary(message string) (string, error) {
	var packet struct {
		GoalVersion            *int64                `json:"goal_version"`
		PlanVersion            *int64                `json:"plan_version"`
		State                  string                `json:"state"`
		ExecutionAllowed       bool                  `json:"execution_allowed"`
		ApprovedConstraintsRef string                `json:"approved_constraints_ref"`
		InputRefs              []string              `json:"input_refs"`
		Execution              *plannerReadExecution `json:"execution_context"`
		UserMessages           []contract.Message    `json:"user_messages"`
	}
	if json.Unmarshal([]byte(message), &packet) != nil || packet.GoalVersion == nil || packet.PlanVersion == nil ||
		packet.Execution == nil || packet.Execution.OwnedWorkPending == nil {
		// An absent/unknown host projection cannot establish settled work.
		p.known, p.reads, p.correctionPending = false, nil, false
		return message, nil
	}
	newGuidance := false
	for _, guidance := range packet.UserMessages {
		if guidance.ID == "" || p.guidance[guidance.ID] {
			continue
		}
		if p.guidance == nil {
			p.guidance = make(map[string]bool)
		}
		p.guidance[guidance.ID] = true
		newGuidance = true
	}
	// The exact delivered message history is retained elsewhere. Acknowledging
	// that batch (and therefore seeing it disappear) is not further guidance.
	packet.UserMessages = nil
	raw, _ := json.Marshal(packet)
	facts := sha256.Sum256(raw)
	if !p.known || facts != p.facts || newGuidance {
		p.reads, p.correctionPending = nil, false
	}
	p.known, p.facts, p.ownedWorkPending = true, facts, *packet.Execution.OwnedWorkPending
	if !p.correctionPending {
		return message, nil
	}
	// Keep the genuine tool results unchanged. The correction belongs to the
	// next fresh host packet, before its ordinary response acknowledgement.
	var envelope map[string]json.RawMessage
	if json.Unmarshal([]byte(message), &envelope) != nil || envelope == nil || envelope["read_progress"] != nil {
		return "", contract.ErrInvalid
	}
	envelope["read_progress"], _ = json.Marshal(contract.RoleFailure{Code: "NO_READ_PROGRESS", Message: NoReadProgressMessage})
	corrected, err := json.Marshal(envelope)
	if err != nil || !boundedText(string(corrected), 32<<10) {
		return "", contract.ErrLimit
	}
	p.correctionPending = false
	return string(corrected), nil
}

func (p *plannerReadProgress) observe(arguments any, content string) error {
	if !p.known || p.ownedWorkPending {
		return nil
	}
	args, ok := arguments.(map[string]any)
	if !ok {
		return nil
	}
	stepID, ok := args["step_id"].(string)
	if !ok || stepID == "" {
		return nil
	}
	canonicalArgs, _ := json.Marshal(arguments)
	key := string(canonicalArgs)
	value, err := roles.ParseToolJSON([]byte(content))
	if err != nil {
		delete(p.reads, key)
		return nil
	}
	object, ok := value.(map[string]any)
	if !ok {
		delete(p.reads, key)
		return nil
	}
	observation, ok := object["observation"].(map[string]any)
	if !ok || observation["step_id"] != stepID || observation["cleanup_pending"] != false {
		delete(p.reads, key)
		return nil
	}
	switch observation["status"] {
	case "completed", "failed", "cancelled", "interrupted", "partial", "needs_input":
	default:
		delete(p.reads, key)
		return nil
	}
	canonicalResult, _ := json.Marshal(value)
	result := sha256.Sum256(canonicalResult)
	previous := p.reads[key]
	if previous.result != result {
		previous = plannerReadObservation{result: result}
	}
	previous.count++
	if p.reads == nil {
		p.reads = make(map[string]plannerReadObservation)
	}
	p.reads[key] = previous
	if previous.count >= 3 {
		return contract.ErrReadNoProgress
	}
	if previous.count == 2 {
		p.correctionPending = true
	}
	return nil
}

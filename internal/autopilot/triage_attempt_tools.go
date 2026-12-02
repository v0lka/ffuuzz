package autopilot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
	"github.com/v0lka/sp4rk/tools"
)

// Stored identities suffice to observe and cancel this delegation's existing attempts.
func (h *TriageHost) assertDelegation(ctx context.Context, binding RoleBinding) (*contract.View, error) {
	view, err := h.service.Get(ctx, binding.TaskID)
	if err != nil {
		return nil, err
	}
	d, ok := view.Document.Delegations[binding.DelegationID]
	if !ok || d.ID != binding.DelegationID || binding.RoleID != "triage" || d.StepID != binding.StepID || d.Epoch != h.service.epoch || d.Execution == nil || d.Execution.RoleID != "triage" || d.PlanVersion != binding.PlanVersion || view.Document.Steps[binding.StepID].Role != "triage" {
		return nil, contract.ErrPermission
	}
	return view, nil
}

// Model tools and result validation additionally require the exact accepted input.
func (h *TriageHost) assertBinding(ctx context.Context, binding RoleBinding) (*contract.View, error) {
	view, err := h.assertDelegation(ctx, binding)
	if err != nil {
		return nil, err
	}
	if binding.Input.TaskID != binding.TaskID || binding.Input.StepID != binding.StepID || binding.Input.RoleID != binding.RoleID || binding.Input.PlanVersion != binding.PlanVersion {
		return nil, contract.ErrPermission
	}
	d := view.Document.Delegations[binding.DelegationID]
	input, err := roles.ParseInput("triage", d.Execution.Input)
	sum := sha256.Sum256(d.Execution.Input)
	if err != nil || hex.EncodeToString(sum[:]) != d.Execution.InputSHA256 || !reflect.DeepEqual(input, &binding.Input) {
		return nil, contract.ErrPermission
	}
	return view, nil
}

func triageOwnsAttempt(binding RoleBinding, record *contract.ReproductionAttempt) bool {
	return record != nil && record.Owner.TaskID == binding.TaskID && record.Owner.PlanVersion == binding.PlanVersion && record.Owner.StepID == binding.StepID && record.Owner.DelegationID == binding.DelegationID
}

// Callers first verify the binding; this list never opens evidence or admits effects.
func (h *TriageHost) ownedAttempts(ctx context.Context, binding RoleBinding) ([]contract.ReproductionAttempt, error) {
	if h.attempts == nil {
		return []contract.ReproductionAttempt{}, nil
	}
	records, err := h.service.ListReproductionAttempts(ctx, binding.TaskID, contract.MaxTaskAttempts, 0)
	if err != nil {
		return nil, err
	}
	owned := []contract.ReproductionAttempt{}
	for _, record := range records {
		if triageOwnsAttempt(binding, &record) {
			owned = append(owned, record)
		}
	}
	return owned, nil
}

func (h *TriageHost) attempt(ctx context.Context, binding RoleBinding, id string) (*contract.ReproductionAttempt, error) {
	if h.attempts == nil || h.ports.Source == nil {
		return nil, contract.ErrPermission
	}
	info, err := h.selected(ctx, binding)
	if err != nil {
		return nil, err
	}
	record, err := h.service.GetReproductionAttempt(ctx, binding.TaskID, id)
	if err != nil {
		return nil, err
	}
	if !triageOwnsAttempt(binding, record) || !triageMember(info.FindingRefs, record.Source.FindingID) || !triageMember(info.RunRefs, record.Source.OccurrenceRunID) || !contract.ValidAttemptResult(record.State, record.Runs, record.Result) {
		return nil, contract.ErrPermission
	}
	expected, err := h.ports.Source(ctx, binding, record.Source.FindingID, record.Source.OccurrenceRunID)
	if err != nil {
		return nil, err
	}
	if record.Source != expected {
		return nil, contract.ErrPermission
	}
	return record, nil
}

type triageAttemptObservation struct {
	AttemptRef      string                 `json:"attempt_ref"`
	FindingRef      string                 `json:"finding_ref"`
	EvidenceRef     string                 `json:"evidence_ref"`
	RunRef          string                 `json:"run_ref"`
	State           contract.AttemptState  `json:"state"`
	CancelRequested bool                   `json:"cancel_requested"`
	Result          contract.AttemptResult `json:"result"`
}

func triageAttemptView(record *contract.ReproductionAttempt) triageAttemptObservation {
	return triageAttemptObservation{AttemptRef: record.ID, FindingRef: record.Source.FindingID, EvidenceRef: record.Source.EvidenceID, RunRef: record.Source.OccurrenceRunID, State: record.State, CancelRequested: record.CancelRequested, Result: copyExecutedAttemptResult(record.Result)}
}

func decodeTriageAttempt(raw json.RawMessage, target any) error {
	value, err := roles.ParseToolJSON(raw)
	object, ok := value.(map[string]any)
	if err != nil || !ok {
		return contract.ErrInvalid
	}
	for _, value := range object {
		if value == nil {
			return contract.ErrInvalid
		}
	}
	return decodeFuzzer(raw, target)
}

func triageReproduceKey(binding RoleBinding, finding, run string) string {
	return "triage-reproduce/" + uuid.NewSHA1(uuid.NameSpaceOID, []byte(binding.TaskID+"/"+binding.DelegationID+"/"+finding+"/"+run)).String()
}

func (h *TriageHost) reproduce(ctx context.Context, binding RoleBinding, finding, run string, runs int) (*contract.ReproductionAttempt, error) {
	info, err := h.selected(ctx, binding)
	if err != nil {
		return nil, err
	}
	if !triageMember(info.FindingRefs, finding) || !triageMember(info.RunRefs, run) {
		return nil, contract.ErrPermission
	}
	key := triageReproduceKey(binding, finding, run)
	// First observe the original receipt. Retries need no new artifact capture
	// and cannot reinterpret a changed run count as another target execution.
	var last error
	for retry := 0; retry <= 5 && ctx.Err() == nil; retry++ {
		view, err := h.assertBinding(ctx, binding)
		if err != nil {
			return nil, err
		}
		receipt, exists := view.Document.Receipts[identity(binding.TaskID, key, "", nil).KeyHash]
		if exists {
			record, err := h.service.GetReproductionAttempt(ctx, binding.TaskID, receipt.EntityID)
			if err != nil {
				return nil, err
			}
			if receipt.Kind != "reproduction_reserved" || !triageOwnsAttempt(binding, record) || record.Source.FindingID != finding || record.Source.OccurrenceRunID != run || record.Runs != runs {
				return nil, contract.ErrConflict
			}
			return h.attempts.Start(ctx, StartAttemptRequest{TaskID: binding.TaskID, AttemptID: record.ID})
		}
		// Always perform a receipt read after a failed save, including its last
		// acknowledgement. Only a confirmed CAS conflict retries a metadata write.
		if retry == 5 || last != nil && !errors.Is(last, contract.ErrConflict) {
			return nil, last
		}
		source, err := h.ports.Source(ctx, binding, finding, run)
		if err != nil {
			return nil, err
		}
		if source.FindingID != finding || source.OccurrenceRunID != run {
			return nil, contract.ErrPermission
		}
		record, err := h.service.ReserveReproductionAttempt(ctx, ReserveAttemptRequest{Command: Command{TaskID: binding.TaskID, Key: key, ExpectedRevision: view.Document.Task.Revision}, DelegationID: binding.DelegationID, Source: source, Runs: runs})
		if err == nil {
			return h.attempts.Start(ctx, StartAttemptRequest{TaskID: binding.TaskID, AttemptID: record.ID})
		}
		last = err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, contract.ErrConflict
}

func (h *TriageHost) attemptTools(binding RoleBinding) []tools.Tool {
	bound := []tools.Tool{}
	add := func(name, description, schema string, write bool, execute func(context.Context, json.RawMessage) (any, error)) {
		group := tools.GroupRemoteRead
		if write {
			group = tools.GroupRemoteWrite
		}
		bound = append(bound, &fuzzerTool{BaseTool: tools.BaseTool{ToolName: name, ToolDescription: description, ToolGroup: group, Policy: tools.PolicyAlwaysAllow, Schema: json.RawMessage(schema)}, execute: func(ctx context.Context, raw json.RawMessage) (any, error) {
			if err := h.service.AuthorizeTool(ctx, binding.TaskID, binding.DelegationID, name); err != nil {
				return nil, err
			}
			value, err := execute(ctx, raw)
			return value, public(err)
		}})
	}
	add("reproduce_finding", "Start or observe one task-owned attempt for this finding and selected occurrence. Retry identical arguments; changed runs conflict. Acceptance is not a verdict.", `{"type":"object","properties":{"finding_ref":{"type":"string","format":"uuid"},"run_ref":{"type":"string","format":"uuid"},"runs":{"type":"integer","minimum":3,"maximum":20}},"required":["finding_ref","run_ref","runs"],"additionalProperties":false}`, true, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var request struct {
			Finding string `json:"finding_ref"`
			Run     string `json:"run_ref"`
			Runs    int    `json:"runs"`
		}
		if decodeTriageAttempt(raw, &request) != nil || !validID(request.Finding) || !validID(request.Run) || request.Runs < 3 || request.Runs > 20 {
			return nil, contract.ErrInvalid
		}
		record, err := h.reproduce(ctx, binding, request.Finding, request.Run, request.Runs)
		if err != nil {
			return nil, err
		}
		return triageAttemptView(record), nil
	})
	for _, name := range []string{"get_reproduction_attempt", "wait_reproduction_attempt", "stop_reproduction"} {
		name := name
		schema := `{"type":"object","properties":{"attempt_ref":{"type":"string","format":"uuid"}},"required":["attempt_ref"],"additionalProperties":false}`
		if name == "wait_reproduction_attempt" {
			schema = `{"type":"object","properties":{"attempt_ref":{"type":"string","format":"uuid"},"wait_ms":{"type":"integer","minimum":0,"maximum":5000}},"required":["attempt_ref"],"additionalProperties":false}`
		}
		add(name, "Observe, wait for, or cancel only an attempt owned by this exact Triage delegation. Unknown/cancelled/failed is never a negative verdict.", schema, name == "stop_reproduction", func(ctx context.Context, raw json.RawMessage) (any, error) {
			var request struct {
				Attempt string `json:"attempt_ref"`
				Wait    int    `json:"wait_ms"`
			}
			if decodeTriageAttempt(raw, &request) != nil || !validID(request.Attempt) || request.Wait < 0 || request.Wait > 5000 {
				return nil, contract.ErrInvalid
			}
			if name != "wait_reproduction_attempt" {
				var fields map[string]json.RawMessage
				_ = json.Unmarshal(raw, &fields)
				if _, exists := fields["wait_ms"]; exists {
					return nil, contract.ErrInvalid
				}
			}
			record, err := h.attempt(ctx, binding, request.Attempt)
			if err != nil {
				return nil, err
			}
			if name == "wait_reproduction_attempt" {
				record, err = h.service.WaitReproductionAttempt(ctx, WaitAttemptRequest{TaskID: binding.TaskID, AttemptID: record.ID, Wait: time.Duration(request.Wait) * time.Millisecond})
			} else if name == "stop_reproduction" {
				for retry := 0; retry < 5 && ctx.Err() == nil; retry++ {
					view, readErr := h.assertBinding(ctx, binding)
					if readErr != nil {
						return nil, readErr
					}
					record, err = h.service.CancelReproductionAttempt(ctx, AttemptRequest{Command: Command{TaskID: binding.TaskID, Key: "stop/attempt/" + request.Attempt, ExpectedRevision: view.Document.Task.Revision}, AttemptID: request.Attempt})
					if !errors.Is(err, contract.ErrConflict) {
						break
					}
				}
			}
			if err != nil {
				return nil, err
			}
			return triageAttemptView(record), nil
		})
	}
	return bound
}

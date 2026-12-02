package cli

import (
	"encoding/json"
	"errors"
	"sync/atomic"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
)

const autopilotContinuationQuestion = "Should the selected saved GET /status fixture be used?"
const autopilotContinuationAnswer = "Use the already selected saved GET /status fixture."

// Only the owned synthetic model boundary asks this question. The application
// still owns questions, answers, explicit continuation, cloned inputs and I/O.
type autopilotProductContinuationModel struct{ continuedReconObserved atomic.Bool }

func (m *autopilotProductContinuationModel) decide(raw []byte) (string, any, error) {
	var request struct {
		Messages []autopilotProductModelMessage
		Tools    []struct{ Function struct{ Name string } }
	}
	if json.Unmarshal(raw, &request) != nil {
		return "", nil, errors.New("invalid continuation model request")
	}
	for _, tool := range request.Tools {
		if tool.Function.Name == "get_task_report_input" {
			return autopilotProductContinuationReport(raw, request.Messages)
		}
	}
	tool, args, err := autopilotProductHTTPDecision(raw)
	if err != nil {
		return "", nil, err
	}
	var input roles.Input
	for _, message := range request.Messages {
		if message.Role == "user" && json.Unmarshal(autopilotProductJSON(message.Content), &input) == nil && input.RoleID == "recon" {
			break
		}
	}
	if input.RoleID != "recon" {
		return tool, args, nil
	}
	if input.Continuation != nil {
		continuation := input.Continuation
		if continuation.PredecessorStepID == input.StepID || len(continuation.Clarifications) != 1 {
			return "", nil, errors.New("continued Recon lost its predecessor or clarification")
		}
		clarification := continuation.Clarifications[0]
		if clarification.OriginDelegationID != continuation.QuestionDelegationID || clarification.Question != autopilotContinuationQuestion || clarification.Answer != autopilotContinuationAnswer || clarification.QuestionID == clarification.AnswerID {
			return "", nil, errors.New("continued Recon did not receive the exact owned answer")
		}
		m.continuedReconObserved.Store(true)
		return tool, args, nil
	}
	if tool != "finish" {
		return tool, args, nil
	}
	encoded, err := json.Marshal(args)
	if err != nil {
		return "", nil, err
	}
	result, err := roles.ParseResult("recon", string(encoded))
	if err != nil {
		return "", nil, err
	}
	result.Outcome = "needs_input"
	result.Summary = "The saved inventory was read; the requested fixture selection needs a user clarification."
	result.Questions = []string{autopilotContinuationQuestion}
	if err := autopilotProductCheckChildFinish(raw, "recon", tool, result); err != nil {
		return "", nil, err
	}
	return tool, result, nil
}

// Historical gaps must stay visible after a continuation. Read every captured
// old/successor step and prove the three replacements finished; zero blocking
// gaps never means the original needs-input result was silently made ready.
func autopilotProductContinuationReport(raw []byte, messages []autopilotProductModelMessage) (responseTool string, responseArgs any, responseErr error) {
	var request struct {
		Tools []struct{ Function struct{ Name string } }
	}
	if json.Unmarshal(raw, &request) != nil {
		return "", nil, errors.New("invalid continuation Reporter envelope")
	}
	expected := map[string]bool{"get_task_report_input": true, "get_step_result": true, "finish": true}
	for _, tool := range request.Tools {
		if !expected[tool.Function.Name] {
			return "", nil, errors.New("continuation Reporter acquired unexpected authority")
		}
		delete(expected, tool.Function.Name)
	}
	if len(expected) != 0 {
		return "", nil, errors.New("continuation Reporter lost a native tool")
	}
	defer func() {
		if responseErr == nil {
			if err := autopilotProductCheckChildFinish(raw, "reporter", responseTool, responseArgs); err != nil {
				responseTool, responseArgs, responseErr = "", nil, err
			}
		}
	}()
	var input roles.Input
	for _, message := range messages {
		if message.Role == "user" && json.Unmarshal(autopilotProductJSON(message.Content), &input) == nil && input.RoleID == "reporter" {
			break
		}
	}
	if input.RoleID != "reporter" || len(input.Input.Sources) != 1 {
		return "", nil, errors.New("continuation Reporter lacks its accepted source")
	}
	observations, last := autopilotProductToolObservations(messages)
	if last == "" {
		return "get_task_report_input", map[string]int{"offset": 0, "limit": 16}, nil
	}
	var page struct {
		Summary struct {
			TaskID             string   `json:"task_id"`
			SourceRef          string   `json:"source_ref"`
			RunCount           int      `json:"run_count"`
			AttemptCount       int      `json:"attempt_count"`
			UniqueFindings     int      `json:"unique_findings"`
			RawFindings        int      `json:"raw_findings"`
			StepCount          int      `json:"step_count"`
			GapCount           int      `json:"gap_count"`
			HistoricalGapCount int      `json:"historical_gap_count"`
			BlockingGaps       []string `json:"blocking_gaps"`
			ManifestComplete   bool     `json:"manifest_complete"`
			CountsExact        bool     `json:"counts_exact"`
			Gaps               []string
		} `json:"summary"`
		Findings []contract.ReportFinding
		StepRefs []string `json:"step_refs"`
		More     bool
	}
	if json.Unmarshal(observations["get_task_report_input"], &page) != nil || page.Summary.TaskID != input.TaskID || page.Summary.SourceRef != input.Input.Sources[0].ID || page.Summary.RunCount != 1 || page.Summary.AttemptCount != 0 || page.Summary.UniqueFindings != 0 || page.Summary.RawFindings != 0 || !page.Summary.ManifestComplete || !page.Summary.CountsExact || page.Summary.BlockingGaps == nil || len(page.Summary.BlockingGaps) != 0 || page.Summary.HistoricalGapCount != 3 || page.Summary.GapCount != 1 || len(page.Summary.Gaps) != 1 || page.Summary.Gaps[0] != "unfinished_steps" || page.Summary.StepCount != 6 || len(page.StepRefs) != 6 || len(page.Findings) != 0 || page.More {
		return "", nil, errors.New("continued Reporter did not observe complete current coverage and retained historical gaps")
	}
	seen := map[string]contract.ReportStep{}
	calls := map[string]string{}
	for _, message := range messages {
		if message.Role == "assistant" {
			for _, call := range message.ToolCalls {
				calls[call.ID] = call.Function.Name
			}
		}
		if message.Role != "tool" || calls[message.ToolCallID] != "get_step_result" {
			continue
		}
		var step struct {
			contract.ReportStep
			DataOmitted bool `json:"data_omitted"`
		}
		if json.Unmarshal(autopilotProductJSON(message.Content), &step) != nil || step.DataOmitted {
			return "", nil, errors.New("continued Reporter received incomplete step data")
		}
		seen[step.Ref] = step.ReportStep
	}
	for _, ref := range page.StepRefs {
		if _, ok := seen[ref]; !ok {
			return "get_step_result", map[string]string{"step_id": ref}, nil
		}
	}
	old, ready, questions := 0, 0, 0
	for _, step := range seen {
		if step.ContinuedByStepID != "" {
			old++
			next, ok := seen[step.ContinuedByStepID]
			if !ok || next.Role != step.Role || next.Status != "completed" || next.Result == nil || next.Result.Outcome != "ready" || roles.ValidateResult(next.Role, next.Result) != nil {
				return "", nil, errors.New("continued Reporter lacks a completed successor for historical work")
			}
			if step.Role == "recon" {
				if step.Status != "needs_input" || step.Result == nil || step.Result.Outcome != "needs_input" || len(step.Result.Questions) != 1 || step.Result.Questions[0] != autopilotContinuationQuestion {
					return "", nil, errors.New("the original Recon question was rewritten in report history")
				}
				questions++
			} else if step.Status != "pending" || step.Result != nil {
				return "", nil, errors.New("pending historical descendants were rewritten")
			}
		} else {
			if step.Status != "completed" || step.Result == nil || step.Result.Outcome != "ready" || roles.ValidateResult(step.Role, step.Result) != nil {
				return "", nil, errors.New("current continued work is not complete")
			}
			ready++
		}
	}
	if old != 3 || ready != 3 || questions != 1 {
		return "", nil, errors.New("report history omitted an original or successor role")
	}
	return "finish", contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "The explicitly continued analysis completed one bounded HTTP run with zero findings. The earlier needs-input attempt and pending descendants remain recorded as covered history.", Data: json.RawMessage(`{"priority_finding_ids":[],"recommendations":[]}`), Limitations: []string{"Earlier required steps did not finish before the explicit continuation; their successors completed."}, Questions: []string{}}, nil
}

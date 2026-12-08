package planner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/autopilot/roles"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/v0lka/sp4rk/agent"
	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/memory"
	"github.com/v0lka/sp4rk/orchestration"
	"github.com/v0lka/sp4rk/tools"
)

var (
	ErrRun         = errors.New("autopilot planner interaction failed")
	ErrWaitingUser = errors.New("autopilot planner is waiting for user input")
)

type executionError struct{ cause error }

func (e executionError) Error() string   { return ErrRun.Error() }
func (e executionError) Unwrap() []error { return []error{ErrRun, e.cause} }

type Outcome string

const (
	OutcomeFinished     Outcome = "finished"
	OutcomePlanPrepared Outcome = "plan_prepared"
)

type RunResult struct {
	Outcome Outcome
	Answer  string
}

type Mode string

const (
	ModePlanning  Mode = "planning"
	ModeExecution Mode = "execution"
	ModeReporting Mode = "reporting"
)

// RunRequest consists only of trusted host bindings. Boundary observes durable
// state before each model decision. Its acknowledgement is committed after a
// valid response, before that response may dispatch a tool or finish.
type RunRequest struct {
	Caller                                agent.LLMCaller
	ModelIdentity                         string
	ContextTokens, OutputTokens, MaxSteps int
	Mode                                  Mode
	Input                                 string
	Tools                                 []tools.Tool
	Authorize                             func(context.Context, string) error
	Boundary                              func(context.Context) (string, func() error, error)
	// PlanPrepared verifies a trusted durable plan postcondition. Tool result
	// text never sets it. A nil callback retains the strict finish-only contract.
	PlanPrepared func(context.Context) (bool, error)
	// FinishAllowed is a host postcondition for an assigned reporting purpose.
	// Until it is true, finish is not advertised to the provider. Once the exact
	// assignment settles, delegate_role is omitted instead. Native tool choices
	// and their arguments still come exclusively from the model.
	FinishAllowed func(context.Context) (bool, error)
}

type cleanContext struct{ context.Context }

func (cleanContext) Value(any) any { return nil }

// Run retains the original answer-only interface. New application callers can
// distinguish a host-verified prepared plan through RunInteraction.
func Run(ctx context.Context, req RunRequest) (string, error) {
	result, err := RunInteraction(ctx, req)
	return result.Answer, err
}

// RunInteraction finishes one interaction, never the FFUUZZ task. A prepared
// plan is an application outcome, not a synthetic SDK finish or task completion.
// Every invocation owns a fresh native Conductor and tracked ContextWindow.
func RunInteraction(ctx context.Context, req RunRequest) (outcome RunResult, runErr error) {
	defer func() {
		if recover() != nil {
			outcome, runErr = RunResult{}, executionError{contract.ErrInvalid}
		}
	}()
	defer func() {
		if caller, ok := req.Caller.(interface{ ClearPrivateContext() }); ok {
			caller.ClearPrivateContext()
		}
	}()
	selectedPrompt, knownMode := systemPromptForMode(req.Mode)
	if ctx == nil || req.Caller == nil || req.Authorize == nil || req.Boundary == nil || !knownMode ||
		req.ContextTokens <= req.OutputTokens || req.ContextTokens > 2_000_000 || req.OutputTokens <= 0 ||
		req.MaxSteps < 1 || req.MaxSteps > 12 || !boundedText(req.Input, 32<<10) || strings.TrimSpace(req.Input) == "" ||
		!boundedText(req.ModelIdentity, 512) || strings.TrimSpace(req.ModelIdentity) == "" || !boundedText(selectedPrompt, 32<<10) || strings.TrimSpace(selectedPrompt) == "" {
		return RunResult{}, executionError{contract.ErrInvalid}
	}
	if err := ctx.Err(); err != nil {
		return RunResult{}, executionError{err}
	}
	if caller, ok := req.Caller.(interface{ ModelIdentity() string }); ok && caller.ModelIdentity() != req.ModelIdentity {
		return RunResult{}, executionError{contract.ErrInvalid}
	}
	if caller, ok := req.Caller.(interface{ ContextLimit() int }); ok && caller.ContextLimit() != req.ContextTokens {
		return RunResult{}, executionError{contract.ErrInvalid}
	}
	registry, descriptors, err := prepareTools(req)
	if err != nil {
		return RunResult{}, executionError{err}
	}
	state := &decisionState{boundary: req.Boundary, originalInput: req.Input}
	prepared := func(call context.Context) bool {
		// sp4rk v0.18 polls the pause checker while a host tool call is in
		// flight. FFUUZZ admits the native pause only at step boundaries: a
		// mid-call pause would abandon the tool goroutine and its host
		// validation, so it is suppressed while any tool executes.
		if registry.inFlight.Load() > 0 {
			return false
		}
		if req.PlanPrepared == nil || state.failure() != nil || call.Err() != nil {
			return false
		}
		ready, err := req.PlanPrepared(call)
		if err != nil {
			state.fail(err)
			return false
		}
		return ready
	}
	registry.state = state
	caller := &plannerCaller{caller: req.Caller, entries: registry.entries, state: state,
		modelIdentity: req.ModelIdentity, outputTokens: req.OutputTokens, maxCalls: req.MaxSteps, finishAllowed: req.FinishAllowed}
	counter := spark.NewSimpleTokenCounter()
	conductor := orchestration.NewConductor(orchestration.ConductorConfig{
		LLM: caller, Tools: registry, TokenCounter: counter, MaxSteps: req.MaxSteps,
		HITLHandler: agent.NoopHITLHandler{}, NonCacheableTools: toolNames(descriptors),
		SystemPrompt: func(context.Context, string, spark.ModelMetadata) string { return selectedPrompt },
		ContextFactory: func(prompt string, _ spark.ModelMetadata, _ string, _ ...orchestration.PruningOverride) agent.ContextManager {
			return memory.NewContextWindow(memory.ContextWindowConfig{
				SystemPrompt: prompt, ModelMeta: spark.ModelMetadata{ContextWindow: req.ContextTokens, OutputLimit: req.OutputTokens},
				Tracker: spark.NewContextTokenTracker(counter), InjectionDefenseEnabled: true,
				Strategy: memory.NewSlidingWindowStrategy(1, 4),
			})
		},
		UserMessageSource: state.next,
		PauseChecker:      prepared,
	})
	defer conductor.Cleanup()
	bb := orchestration.NewMapBlackboard()
	bb.SetOriginalRequest(req.Input)
	result, err := conductor.Run(cleanContext{ctx}, req.Input, bb, descriptors, &agent.NoopEvents{}, "sliding_window")
	if err := ctx.Err(); err != nil {
		return RunResult{}, executionError{err}
	}
	if state.failure() != nil {
		return RunResult{}, executionError{state.failure()}
	}
	paused := result != nil && result.Status == orchestration.ExecutionStatusPaused && errors.Is(err, agent.ErrPaused)
	partial := result != nil && result.Status == orchestration.ExecutionStatusPartial && err == nil
	if err != nil && !paused {
		return RunResult{}, executionError{err}
	}
	// The SDK checks its iteration limit before PauseChecker. A plan committed
	// on the final iteration therefore returns Partial, with a genuine tool
	// step. Recheck its durable postcondition without calling the model again.
	planPrepared := prepared(ctx)
	if err := ctx.Err(); err != nil {
		return RunResult{}, executionError{err}
	}
	if state.failure() != nil {
		return RunResult{}, executionError{state.failure()}
	}
	if planPrepared && (paused || partial) && validPreparedPlanTrajectory(result.Steps, req.MaxSteps) {
		return RunResult{Outcome: OutcomePlanPrepared, Answer: "Plan prepared. Waiting for your Start."}, nil
	}
	if err != nil {
		return RunResult{}, executionError{err}
	}
	if result == nil || result.Status != orchestration.ExecutionStatusSuccess || len(result.Steps) == 0 || len(result.Steps) > 4*req.MaxSteps {
		return RunResult{}, executionError{contract.ErrInvalid}
	}
	last := result.Steps[len(result.Steps)-1]
	if last.Action.Name != "finish" || last.IsError {
		return RunResult{}, executionError{contract.ErrInvalid}
	}
	answer, err := finishAnswer(last.Action.Input)
	if err != nil || answer != result.Output {
		return RunResult{}, executionError{contract.ErrInvalid}
	}
	if req.FinishAllowed != nil {
		allowed, err := req.FinishAllowed(ctx)
		if err != nil {
			return RunResult{}, executionError{err}
		}
		if !allowed {
			return RunResult{}, executionError{contract.ErrReportingPending}
		}
	}
	return RunResult{Outcome: OutcomeFinished, Answer: answer}, nil
}

func validPreparedPlanTrajectory(steps []agent.Step, maxSteps int) bool {
	if len(steps) == 0 || len(steps) > 4*maxSteps {
		return false
	}
	for index := len(steps) - 1; index >= 0; index-- {
		step := steps[index]
		if step.Action.Name != "" {
			return step.Action.Name == "propose_plan" && step.Action.ID != "" && !step.IsError
		}
		// A native boundary/wrap-up nudge may follow the tool. Other empty
		// assistant output is not evidence of a successful plan handoff.
		if step.Thought != "" || step.ReasoningContent != "" || len(step.ReasoningItems) != 0 || strings.TrimSpace(step.UserNudge) == "" || step.IsError {
			return false
		}
	}
	return false
}

type decisionState struct {
	boundary                 func(context.Context) (string, func() error, error)
	ack                      func() error
	mu                       sync.Mutex
	err                      error
	rejectedPlans            int
	goalVersion, planVersion int64
	observedVersion          bool
	boundaryPackets          map[string]string
	latestBoundary           string
	originalInput            string
	executionProgress        string
	readProgress             plannerReadProgress
}

// fail records the first terminal interaction failure. The pause checker may
// read err while a detached tool goroutine is still finishing, so access is
// guarded; see toolExecutor.inFlight for the boundary contract.
func (s *decisionState) fail(err error) {
	s.mu.Lock()
	if s.err == nil {
		s.err = err
	}
	s.mu.Unlock()
}

func (s *decisionState) failure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *decisionState) next(ctx context.Context) string {
	if s.failure() != nil {
		return ""
	}
	message, ack, err := s.boundary(ctx)
	if err != nil {
		s.fail(err)
		return ""
	}
	if !boundedText(message, 32<<10) || strings.TrimSpace(message) != "" && ack == nil {
		s.fail(contract.ErrInvalid)
		return ""
	}
	message, err = s.readProgress.boundary(message)
	if err != nil {
		s.fail(err)
		return ""
	}
	s.ack = ack
	s.rememberBoundary(message)
	var authority struct {
		GoalVersion      *int64          `json:"goal_version"`
		PlanVersion      *int64          `json:"plan_version"`
		ExecutionContext json.RawMessage `json:"execution_context"`
	}
	if json.Unmarshal([]byte(message), &authority) == nil && authority.GoalVersion != nil && authority.PlanVersion != nil {
		progress := string(authority.ExecutionContext)
		if s.observedVersion && (s.goalVersion != *authority.GoalVersion || s.planVersion != *authority.PlanVersion || s.executionProgress != progress) {
			s.rejectedPlans = 0
		}
		s.goalVersion, s.planVersion, s.observedVersion = *authority.GoalVersion, *authority.PlanVersion, true
		s.executionProgress = progress
	}
	return message
}

type plannerTool struct {
	tool       tools.Tool
	schema     *jsonschema.Schema
	descriptor tools.ToolDescriptor
}

type toolExecutor struct {
	entries   map[string]plannerTool
	authorize func(context.Context, string) error
	state     *decisionState
	// inFlight counts tool calls currently executing on sp4rk's detached
	// tool goroutines (one per Execute). The pause checker reads it to keep
	// pause decisions at step boundaries, matching the pre-v0.18 contract.
	inFlight atomic.Int32
}

func prepareTools(req RunRequest) (*toolExecutor, []tools.ToolDescriptor, error) {
	if len(req.Tools) > 7 {
		return nil, nil, contract.ErrLimit
	}
	executor := &toolExecutor{entries: make(map[string]plannerTool, len(req.Tools)+1), authorize: req.Authorize}
	descriptors := make([]tools.ToolDescriptor, 0, len(req.Tools)+1)
	totalSchema := 0
	for _, tool := range req.Tools {
		if tool == nil {
			return nil, nil, contract.ErrInvalid
		}
		name, description, group := tool.Name(), tool.Description(), tools.ToolGroupOf(tool)
		if !policy.HostAllowsTool("planner", name) || !boundedText(description, 4096) || strings.TrimSpace(description) == "" ||
			group != tools.GroupRemoteRead && group != tools.GroupRemoteWrite || tool.DefaultPolicy() != tools.PolicyAlwaysAllow {
			return nil, nil, contract.ErrPermission
		}
		if _, exists := executor.entries[name]; exists {
			return nil, nil, contract.ErrInvalid
		}
		schema, canonical, err := roles.CompileToolSchema(tool.InputSchema())
		if err != nil {
			return nil, nil, err
		}
		totalSchema += len(canonical)
		if totalSchema > 128<<10 {
			return nil, nil, contract.ErrLimit
		}
		descriptor := tools.ToolDescriptor{Name: name, Description: description, InputSchema: canonical,
			Source: "ffuuzz", SourceCategory: tools.SourceCategoryCore, Group: group}
		executor.entries[name] = plannerTool{tool: tool, schema: schema, descriptor: descriptor}
		descriptors = append(descriptors, descriptor)
	}
	schema, canonical, err := roles.CompileToolSchema([]byte(`{"type":"object","properties":{"answer":{"type":"string","minLength":1,"maxLength":4096}},"required":["answer"],"additionalProperties":false}`))
	if err != nil {
		return nil, nil, err
	}
	finish := tools.ToolDescriptor{Name: "finish", Description: "End this Planner interaction with a concise answer; this does not complete the FFUUZZ task.",
		InputSchema: canonical, Source: "ffuuzz", SourceCategory: tools.SourceCategoryCore, Group: tools.GroupSystem}
	executor.entries["finish"] = plannerTool{schema: schema, descriptor: finish}
	descriptors = append(descriptors, finish)
	return executor, descriptors, nil
}

func (e *toolExecutor) Execute(ctx context.Context, name string, input json.RawMessage) (result tools.ToolResult, err error) {
	e.inFlight.Add(1)
	defer e.inFlight.Add(-1)
	defer func() {
		if recover() != nil {
			e.state.fail(contract.ErrInvalid)
			result, err = tools.ToolResult{}, executionError{contract.ErrInvalid}
		}
	}()
	if err := ctx.Err(); err != nil {
		e.state.fail(err)
		return tools.ToolResult{}, executionError{err}
	}
	entry, exists := e.entries[name]
	if !exists || name == "finish" || entry.tool == nil {
		e.state.fail(contract.ErrPermission)
		return tools.ToolResult{}, executionError{contract.ErrPermission}
	}
	value, err := roles.ParseToolJSON(input)
	if err != nil || entry.schema.Validate(value) != nil {
		e.state.fail(contract.ErrInvalid)
		return tools.ToolResult{}, executionError{contract.ErrInvalid}
	}
	if err := e.authorize(ctx, name); err != nil {
		e.state.fail(err)
		return tools.ToolResult{}, executionError{err}
	}
	if err := ctx.Err(); err != nil {
		e.state.fail(err)
		return tools.ToolResult{}, executionError{err}
	}
	result, err = entry.tool.Execute(ctx, bytes.Clone(input))
	if err != nil {
		e.state.fail(err)
		return tools.ToolResult{}, executionError{err}
	}
	if !boundedText(result.Content, 32<<10) {
		e.state.fail(contract.ErrLimit)
		return tools.ToolResult{}, executionError{contract.ErrLimit}
	}
	if err := ctx.Err(); err != nil {
		e.state.fail(err)
		return tools.ToolResult{}, executionError{err}
	}
	if !result.IsError && name == "get_step_result" {
		if err := e.state.readProgress.observe(value, result.Content); err != nil {
			e.state.fail(err)
			return result, executionError{err}
		}
	}
	if result.IsError {
		result.Content = failureContent(result.Content)
		var failure contract.RoleFailure
		if name == "propose_plan" && json.Unmarshal([]byte(result.Content), &failure) == nil && failure.Code != "" {
			e.state.rejectedPlans++
			// Permit two corrective decisions, then end this failed interaction
			// instead of spending the remaining model budget on rejected writes.
			if e.state.rejectedPlans >= 3 {
				e.state.fail(contract.ErrNoProgress)
				return tools.ToolResult{}, executionError{contract.ErrNoProgress}
			}
		}
	}
	return result, nil
}

// Host failures retain only a closed semantic category with a fixed message.
// Tool-supplied prose and retry hints never cross this boundary unchanged.
func failureContent(content string) string {
	const fallback = "The requested FFUUZZ Planner action failed."
	value, err := roles.ParseToolJSON([]byte(content))
	object, ok := value.(map[string]any)
	if err != nil || !ok || len(object) != 3 {
		return fallback
	}
	code, codeOK := object["code"].(string)
	message, messageOK := object["message"].(string)
	_, retryOK := object["retryable"].(bool)
	if !codeOK || !messageOK || !retryOK || !boundedText(message, 512) {
		return fallback
	}
	var safeMessage string
	switch code {
	case "OPERATION_FAILED":
		safeMessage = "Role execution failed"
	case "INTERRUPTED":
		safeMessage = "Role execution was interrupted"
	case "BUDGET_EXHAUSTED":
		safeMessage = "Task budget was exhausted"
	case "MODEL_CONTEXT_LIMIT":
		safeMessage = "Configured model context is too small for this request"
	case "INVALID_ROLE_RESULT":
		safeMessage = "Role result did not pass validation"
	case "PLAN_SOURCE_ROLE_INVALID":
		safeMessage = PlanSourceRoleMessage
	case "PERMISSION_DENIED":
		safeMessage = "Role permission was denied"
	case "BACKEND_UNAVAILABLE":
		safeMessage = "Role capabilities are unavailable"
	case "INPUTS_UNAVAILABLE":
		safeMessage = "Selected execution inputs are unavailable"
	case "IDENTITY_CONFLICT":
		safeMessage = "Task state or identity changed"
	case "NO_PLAN_PROGRESS":
		safeMessage = NoPlanProgressMessage
	default:
		if failure := contract.ModelFailure(code); failure != nil {
			safeMessage = failure.Message
		} else {
			return fallback
		}
	}
	raw, _ := json.Marshal(contract.RoleFailure{Code: code, Message: safeMessage})
	return string(raw)
}

func (*toolExecutor) GetToolSource(string) string { return "ffuuzz" }
func (*toolExecutor) IsToolUntrusted(string) bool { return true }
func (*toolExecutor) CacheStrategy(context.Context, string, json.RawMessage) tools.CacheMode {
	return tools.CacheModeDefault
}

type plannerCaller struct {
	caller          agent.LLMCaller
	entries         map[string]plannerTool
	state           *decisionState
	modelIdentity   string
	outputTokens    int
	maxCalls, calls int
	finishAllowed   func(context.Context) (bool, error)
}

func (c *plannerCaller) Call(ctx context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
	if c.state.failure() != nil {
		return nil, executionError{c.state.failure()}
	}
	if err := ctx.Err(); err != nil {
		return nil, executionError{err}
	}
	if c.calls >= c.maxCalls || request.MaxTokens != c.outputTokens || request.Model != "" || len(request.Tools) != len(c.entries) || request.CallPurpose != spark.CallPurposeExecutor {
		return nil, executionError{contract.ErrInvalid}
	}
	c.calls++
	request.Messages = c.state.currentAuthorityHistory(request.Messages)
	finishAllowed := true
	if c.finishAllowed != nil {
		var err error
		finishAllowed, err = c.finishAllowed(ctx)
		if err != nil {
			return nil, executionError{err}
		}
		selected := make([]spark.ToolDefinition, 0, len(request.Tools))
		for _, definition := range request.Tools {
			if definition.Name == "finish" && !finishAllowed || definition.Name == "delegate_role" && finishAllowed {
				continue
			}
			selected = append(selected, definition)
		}
		request.Tools = selected
		if len(selected) == 0 {
			return nil, executionError{contract.ErrReportingPending}
		}
	}
	response, err := c.caller.Call(ctx, request)
	if err != nil {
		return nil, executionError{err}
	}
	if err := ctx.Err(); err != nil {
		return nil, executionError{err}
	}
	if response == nil || response.Message.Role != "assistant" || len(response.Message.ToolCalls) != 1 || response.StopReason != "tool_use" ||
		!boundedText(response.Message.Content, 32<<10) || response.Model != "" && response.Model != strings.TrimPrefix(c.modelIdentity, "openai/") ||
		response.Usage.InputTokens < 0 || response.Usage.OutputTokens < 0 || response.Usage.InputTokens > 1_000_000_000 || response.Usage.OutputTokens > 1_000_000_000 {
		return nil, executionError{contract.ErrInvalid}
	}
	call := response.Message.ToolCalls[0]
	entry, exists := c.entries[call.Name]
	value, err := roles.ParseToolJSON(call.Input)
	if !exists || !boundedText(call.ID, 128) || strings.TrimSpace(call.ID) == "" || err != nil || entry.schema.Validate(value) != nil {
		return nil, executionError{contract.ErrInvalid}
	}
	if c.finishAllowed != nil && finishAllowed && call.Name == "delegate_role" {
		return nil, executionError{contract.ErrInvalid}
	}
	if call.Name == "finish" {
		if !finishAllowed {
			return nil, executionError{contract.ErrReportingPending}
		}
		if _, err := finishAnswer(call.Input); err != nil {
			return nil, executionError{err}
		}
	}
	if c.state.ack != nil {
		ack := c.state.ack
		c.state.ack = nil
		if err := ack(); err != nil {
			return nil, executionError{err}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, executionError{err}
	}
	clone := *response
	clone.Message = spark.Message{Role: "assistant", Content: response.Message.Content,
		ToolCalls: []spark.ToolCall{{ID: call.ID, Name: call.Name, Input: bytes.Clone(call.Input)}}}
	clone.Reasoning = ""
	return &clone, nil
}

func finishAnswer(raw []byte) (string, error) {
	value, err := roles.ParseToolJSON(raw)
	object, ok := value.(map[string]any)
	if err != nil || !ok || len(object) != 1 {
		return "", contract.ErrInvalid
	}
	answer, ok := object["answer"].(string)
	if !ok || !boundedText(answer, 4096) || strings.TrimSpace(answer) == "" {
		return "", contract.ErrInvalid
	}
	return answer, nil
}

func boundedText(text string, limit int) bool {
	return len(text) <= limit && utf8.ValidString(text) && !strings.ContainsRune(text, '\x00')
}

func toolNames(descriptors []tools.ToolDescriptor) []string {
	names := make([]string, len(descriptors))
	for i, descriptor := range descriptors {
		names[i] = descriptor.Name
	}
	return names
}

package roles

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"unicode/utf8"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/v0lka/sp4rk/agent"
	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/memory"
	"github.com/v0lka/sp4rk/tools"
)

// ErrRun reports execution failure without including model, tool or SDK text.
// errors.Is still exposes the underlying cancellation and application category.
var ErrRun = errors.New("autopilot role execution failed")

type executionError struct{ cause error }

func (e executionError) Error() string   { return ErrRun.Error() }
func (e executionError) Unwrap() []error { return []error{ErrRun, e.cause} }

// RunRequest contains trusted, host-resolved execution inputs. Tools must be
// task-bound adapters; the runner never discovers builtins or ambient profiles.
type RunRequest struct {
	Profile                     Profile
	Input                       []byte
	Caller                      agent.LLMCaller
	ModelIdentity               string
	ContextTokens, OutputTokens int
	Tools                       []tools.Tool
	Authorize                   func(context.Context, string) error
	ValidateCandidate           func(context.Context, *contract.RoleResult) error
}

// executionContext retains cancellation/deadline while dropping ambient SDK
// workspace, cache, resume, verification and trajectory capabilities.
type executionContext struct{ context.Context }

func (executionContext) Value(any) any { return nil }

// Run owns the only collector of the native single-result channel. A successful
// return is a validated candidate; the host still verifies ownership and commits
// the Delegation before publishing a completed FFUUZZ step.
func Run(ctx context.Context, req RunRequest) (validated *contract.RoleResult, runErr error) {
	defer func() {
		if recover() != nil {
			validated, runErr = nil, executionError{contract.ErrInvalid}
		}
	}()
	defer func() {
		// Resolve at exit so a structured-finish clone owns its private state.
		if caller, ok := req.Caller.(interface{ ClearPrivateContext() }); ok {
			caller.ClearPrivateContext()
		}
	}()
	if ctx == nil {
		return nil, contract.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, executionError{err}
	}
	input, err := ParseInput(req.Profile.RoleID, req.Input)
	if err != nil || req.Caller == nil || req.Authorize == nil || req.Profile.MaxSteps < 1 || req.Profile.MaxSteps > 12 ||
		!runnerText(req.Profile.Body, 32<<10) || strings.TrimSpace(req.Profile.Body) == "" ||
		!runnerText(req.ModelIdentity, 512) || strings.TrimSpace(req.ModelIdentity) == "" || !profilePreference(req.Profile.RoleID, req.Profile.Preference) ||
		req.ContextTokens <= req.OutputTokens || req.ContextTokens > 2_000_000 || req.OutputTokens <= 0 {
		return nil, contract.ErrInvalid
	}
	structured := false
	if factory, ok := req.Caller.(interface{ WithStructuredFinish() agent.LLMCaller }); ok {
		original := req.Caller
		req.Caller = factory.WithStructuredFinish()
		if req.Caller == nil {
			return nil, contract.ErrInvalid
		}
		if before, ok := original.(interface{ ModelIdentity() string }); ok {
			after, present := req.Caller.(interface{ ModelIdentity() string })
			if !present || before.ModelIdentity() != after.ModelIdentity() {
				return nil, contract.ErrInvalid
			}
		}
		if before, ok := original.(interface{ ContextLimit() int }); ok {
			after, present := req.Caller.(interface{ ContextLimit() int })
			if !present || before.ContextLimit() != after.ContextLimit() {
				return nil, contract.ErrInvalid
			}
		}
		structured = true
	}
	if caller, ok := req.Caller.(interface{ ModelIdentity() string }); ok && caller.ModelIdentity() != req.ModelIdentity {
		return nil, contract.ErrInvalid
	}
	if caller, ok := req.Caller.(interface{ ContextLimit() int }); ok && caller.ContextLimit() != req.ContextTokens {
		return nil, contract.ErrInvalid
	}
	registry, descriptors, err := prepareRunnerTools(req, structured)
	if err != nil {
		return nil, err
	}
	caller := &runnerCaller{caller: req.Caller, tools: registry.entries, outputTokens: req.OutputTokens,
		modelIdentity: req.ModelIdentity, maxCalls: req.Profile.MaxSteps, roleID: req.Profile.RoleID, structured: structured}
	body := req.Profile.Body
	if structured {
		body = structuredProfileBody(body)
		if req.Profile.RoleID == "fuzzer" {
			body = strings.ReplaceAll(body, `"operation_refs":`, `"background_operation_refs":`)
			body = strings.ReplaceAll(body, "`data.operation_refs`", "`data.background_operation_refs`")
		}
	}
	counter := spark.NewSimpleTokenCounter()
	window := memory.NewContextWindow(memory.ContextWindowConfig{
		SystemPrompt:            body,
		ModelMeta:               spark.ModelMetadata{ContextWindow: req.ContextTokens, OutputLimit: req.OutputTokens},
		Tracker:                 spark.NewContextTokenTracker(counter),
		InjectionDefenseEnabled: true,
		// No model-powered summarizer or hidden inference is introduced here.
		Strategy: memory.NewSlidingWindowStrategy(1, 4),
	})
	window.SetTask(string(bytes.Clone(req.Input)))
	executor := agent.NewExecutor(caller, registry, req.Profile.MaxSteps,
		agent.WithTokenCounter(counter), agent.WithSuppressAssistantEvents(true),
		agent.WithEvents(&agent.NoopEvents{}), agent.WithHITL(agent.NoopHITLHandler{}))
	executor.SetLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	executor.SetChecklistGateEnabled(false)
	if req.ValidateCandidate != nil {
		executor.SetFinishGuard(caller.candidateGuard(req.ValidateCandidate))
	}
	workCtx := executionContext{ctx}
	// v0.18 reports a display-only host model identity in the SubAgentLaunch
	// event; the NoopEvents sink discards it and it never pins the model.
	channel := agent.RunSubAgent(workCtx, input.StepID, executor, window, descriptors,
		"FFUUZZ "+req.Profile.RoleID, req.ModelIdentity, &agent.NoopEvents{}, nil)
	// Never abandon the collector on observer cancellation: the same context
	// cancels native calls/tools, and the host owns draining accepted work.
	result, received := <-channel
	if !received {
		return nil, executionError{contract.ErrInvalid}
	}
	if err := ctx.Err(); err != nil {
		return nil, executionError{err}
	}
	if caller.validationErr != nil {
		return nil, executionError{caller.validationErr}
	}
	if result.Error != nil {
		return nil, executionError{result.Error}
	}
	if result.StepID != input.StepID || len(result.Steps) == 0 || len(result.Steps) > 4*req.Profile.MaxSteps {
		return nil, executionError{contract.ErrInvalid}
	}
	actions := 0
	for i, step := range result.Steps {
		if step.Action.Name == "" {
			continue
		}
		actions++
		if _, exists := registry.entries[step.Action.Name]; !exists || step.Action.Name == "finish" && i != len(result.Steps)-1 {
			return nil, executionError{contract.ErrInvalid}
		}
	}
	if actions > req.Profile.MaxSteps {
		return nil, executionError{contract.ErrInvalid}
	}
	last := result.Steps[len(result.Steps)-1]
	if last.Action.Name != "finish" || last.IsError {
		return nil, executionError{contract.ErrInvalid}
	}
	if structured && (last.Action.ID != caller.finishID || !bytes.Equal(last.Action.Input, caller.finishInput)) {
		return nil, executionError{contract.ErrInvalid}
	}
	answer, err := runnerFinish(last.Action.Input)
	if err != nil || answer != result.Output || structured && answer != caller.finishAnswer {
		return nil, executionError{contract.ErrInvalid}
	}
	validated, err = ParseResult(req.Profile.RoleID, answer)
	if err != nil {
		return nil, executionError{err}
	}
	return validated, nil
}

type runnerTool struct {
	tool       tools.Tool
	schema     *jsonschema.Schema
	descriptor tools.ToolDescriptor
}

type runnerRegistry struct {
	entries   map[string]runnerTool
	authorize func(context.Context, string) error
}

func prepareRunnerTools(req RunRequest, structured bool) (_ *runnerRegistry, _ []tools.ToolDescriptor, err error) {
	defer func() {
		if recover() != nil {
			err = contract.ErrInvalid
		}
	}()
	groups, err := runnerGroups(req.Profile.Preference)
	if err != nil || len(req.Tools) > 24 {
		return nil, nil, contract.ErrInvalid
	}
	registry := &runnerRegistry{entries: make(map[string]runnerTool, len(req.Tools)+1), authorize: req.Authorize}
	descriptors := make([]tools.ToolDescriptor, 0, len(req.Tools)+1)
	totalSchema := 0
	for _, tool := range req.Tools {
		if tool == nil {
			return nil, nil, contract.ErrInvalid
		}
		name, description, group := tool.Name(), tool.Description(), tools.ToolGroupOf(tool)
		if !policy.HostAllowsTool(req.Profile.RoleID, name) || !groups[group] || !runnerText(description, 4096) ||
			strings.TrimSpace(description) == "" || tool.DefaultPolicy() != tools.PolicyAlwaysAllow {
			return nil, nil, contract.ErrPermission
		}
		if _, exists := registry.entries[name]; exists {
			return nil, nil, contract.ErrInvalid
		}
		schema, canonical, compileErr := runnerSchema(tool.InputSchema())
		if compileErr != nil {
			return nil, nil, contract.ErrInvalid
		}
		totalSchema += len(canonical)
		if totalSchema > 128<<10 {
			return nil, nil, contract.ErrLimit
		}
		descriptor := tools.ToolDescriptor{Name: name, Description: description, InputSchema: canonical,
			Source: "ffuuzz", SourceCategory: tools.SourceCategoryCore, Group: group}
		registry.entries[name] = runnerTool{tool: tool, schema: schema, descriptor: descriptor}
		descriptors = append(descriptors, descriptor)
	}
	// SDK intercepts finish before registry/HITL. Its stricter descriptor still
	// constrains the model caller; the trajectory is independently checked above.
	finishSchema := json.RawMessage(`{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"],"additionalProperties":false}`)
	finishDescription := "Finish this role by returning the required JSON result in answer."
	if structured {
		finishSchema, err = fullSchemaFor(req.Profile.RoleID)
		if err != nil {
			return nil, nil, err
		}
		if req.Profile.RoleID == "fuzzer" {
			finishSchema = bytes.ReplaceAll(finishSchema, []byte(`"operation_refs"`), []byte(`"background_operation_refs"`))
		}
		finishDescription = "Finish this role through a native tool call with the complete result object matching this schema. Do not print a tool call or a final answer as text. Partial requires a concrete limitation; needs_input requires a concrete question."
	}
	schema, canonical, err := runnerSchema(finishSchema)
	if err != nil {
		return nil, nil, contract.ErrInvalid
	}
	if totalSchema+len(canonical) > 128<<10 {
		return nil, nil, contract.ErrLimit
	}
	finish := tools.ToolDescriptor{Name: "finish", Description: finishDescription,
		InputSchema: canonical, Source: "ffuuzz", SourceCategory: tools.SourceCategoryCore, Group: tools.GroupSystem}
	registry.entries["finish"] = runnerTool{schema: schema, descriptor: finish}
	descriptors = append(descriptors, finish)
	return registry, descriptors, nil
}

func runnerGroups(preference any) (map[tools.ToolGroup]bool, error) {
	groups := map[tools.ToolGroup]bool{tools.GroupSystem: true}
	switch preference := preference.(type) {
	case string:
		if preference != "read-only" {
			return nil, contract.ErrInvalid
		}
		groups[tools.GroupLocalRead], groups[tools.GroupRemoteRead] = true, true
	case []string:
		if len(preference) == 0 {
			return nil, contract.ErrInvalid
		}
		for _, value := range preference {
			group := tools.ToolGroup(strings.ReplaceAll(value, "-", "_"))
			if !tools.IsValidToolGroup(group) || groups[group] && group != tools.GroupSystem {
				return nil, contract.ErrInvalid
			}
			groups[group] = true
		}
	default:
		return nil, contract.ErrInvalid
	}
	return groups, nil
}

func (r *runnerRegistry) Execute(ctx context.Context, name string, input json.RawMessage) (result tools.ToolResult, err error) {
	defer func() {
		if recover() != nil {
			result, err = tools.ToolResult{}, executionError{contract.ErrInvalid}
		}
	}()
	if err := ctx.Err(); err != nil {
		return tools.ToolResult{}, executionError{err}
	}
	entry, exists := r.entries[name]
	if !exists || name == "finish" || entry.tool == nil {
		return tools.ToolResult{}, executionError{contract.ErrPermission}
	}
	value, err := runnerJSON(input)
	if err != nil || entry.schema.Validate(value) != nil {
		return tools.ToolResult{}, executionError{contract.ErrInvalid}
	}
	if err := r.authorize(ctx, name); err != nil {
		return tools.ToolResult{}, executionError{err}
	}
	if err := ctx.Err(); err != nil {
		return tools.ToolResult{}, executionError{err}
	}
	result, err = entry.tool.Execute(ctx, bytes.Clone(input))
	if err != nil {
		return tools.ToolResult{}, executionError{err}
	}
	if !runnerText(result.Content, 32<<10) {
		return tools.ToolResult{}, executionError{contract.ErrLimit}
	}
	if result.IsError {
		// Domain adapters may return provider/SQL details by mistake. Failed tool
		// content is never injected back into the model by this boundary.
		result.Content = "The requested FFUUZZ tool action failed."
	}
	return result, nil
}

func (r *runnerRegistry) GetToolSource(string) string { return "ffuuzz" }
func (r *runnerRegistry) IsToolUntrusted(string) bool { return true }
func (r *runnerRegistry) CacheStrategy(context.Context, string, json.RawMessage) tools.CacheMode {
	return tools.CacheModeDefault
}

type runnerCaller struct {
	caller          agent.LLMCaller
	tools           map[string]runnerTool
	outputTokens    int
	modelIdentity   string
	maxCalls, calls int
	roleID          string
	structured      bool
	finishID        string
	finishInput     []byte
	finishAnswer    string
	candidate       *contract.RoleResult
	validationErr   error
	rejectedResults int
}

func (c *runnerCaller) Call(ctx context.Context, req spark.ChatRequest) (response *spark.ChatResponse, err error) {
	defer func() {
		if recover() != nil {
			response, err = nil, executionError{contract.ErrInvalid}
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, executionError{err}
	}
	if c.validationErr != nil {
		return nil, executionError{c.validationErr}
	}
	if req.MaxTokens != c.outputTokens || len(req.Tools) != len(c.tools) || req.Model != "" || c.calls >= c.maxCalls {
		return nil, executionError{contract.ErrInvalid}
	}
	c.calls++
	response, err = c.caller.Call(ctx, req)
	if err != nil {
		return nil, executionError{err}
	}
	if err := ctx.Err(); err != nil {
		return nil, executionError{err}
	}
	if response == nil || response.Message.Role != "assistant" || len(response.Message.ToolCalls) != 1 ||
		!runnerText(response.Message.Content, 32<<10) || response.StopReason != "tool_use" ||
		response.Model != "" && response.Model != strings.TrimPrefix(c.modelIdentity, "openai/") ||
		response.Usage.InputTokens < 0 || response.Usage.OutputTokens < 0 || response.Usage.InputTokens > 1_000_000_000 || response.Usage.OutputTokens > 1_000_000_000 {
		return nil, executionError{contract.ErrInvalid}
	}
	call := response.Message.ToolCalls[0]
	entry, exists := c.tools[call.Name]
	value, parseErr := runnerJSON(call.Input)
	if !exists || call.ID == "" || !runnerText(call.ID, 128) || parseErr != nil || entry.schema.Validate(value) != nil {
		return nil, executionError{contract.ErrInvalid}
	}
	if call.Name == "finish" {
		if c.structured {
			parsed, err := ParseNativeResult(c.roleID, string(call.Input))
			if err != nil {
				return nil, executionError{err}
			}
			c.candidate = parsed
			answer := string(call.Input)
			if c.roleID == "fuzzer" {
				canonical, err := json.Marshal(parsed)
				if err != nil {
					return nil, executionError{contract.ErrInvalid}
				}
				answer = string(canonical)
			}
			wrapped, err := json.Marshal(map[string]string{"answer": answer})
			if err != nil || len(wrapped) > 32<<10 {
				return nil, executionError{contract.ErrLimit}
			}
			c.finishID, c.finishInput, c.finishAnswer = call.ID, bytes.Clone(wrapped), answer
			call.Input = wrapped
		} else {
			answer, err := runnerFinish(call.Input)
			if err != nil {
				return nil, executionError{err}
			}
			c.candidate, err = ParseResult(c.roleID, answer)
			if err != nil {
				return nil, executionError{err}
			}
		}
	}
	// Copy caller-owned fields and remove reasoning before native history/events.
	clone := *response
	clone.Message = spark.Message{Role: "assistant", Content: response.Message.Content,
		ToolCalls: []spark.ToolCall{{ID: call.ID, Name: call.Name, Input: bytes.Clone(call.Input)}}}
	clone.Reasoning = ""
	return &clone, nil
}

func runnerFinish(raw []byte) (string, error) {
	value, err := runnerJSON(raw)
	object, ok := value.(map[string]any)
	if err != nil || !ok || len(object) != 1 {
		return "", contract.ErrInvalid
	}
	answer, ok := object["answer"].(string)
	if !ok || !runnerText(answer, 32<<10) || strings.TrimSpace(answer) == "" {
		return "", contract.ErrInvalid
	}
	return answer, nil
}

func runnerText(value string, limit int) bool {
	return len(value) <= limit && utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}

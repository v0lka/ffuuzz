package llm

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"ffuuzz/internal/config"
	"github.com/v0lka/sp4rk/agent"
	spark "github.com/v0lka/sp4rk/llm"
)

const (
	maxAgentTextBytes   = 32 << 10
	maxAgentSchemaBytes = 32 << 10
	maxAgentTools       = 64
)

// AgentOptions applies to one immutable agent connection. ContextTokens may
// lower the configured backend cap; estimates do not guarantee tokenizer size.
type AgentOptions struct {
	// Trusted startup hooks prepare the managed engine before request timeouts
	// and exact preflight. They never change prompts, budgets or model identity.
	Prepare               func(context.Context) error
	WrapTransport         func(http.RoundTripper) http.RoundTripper
	ContextTokens         int
	RequireExplicitFinish bool
	// AllowDeferredFinish lets the host temporarily omit finish from a strict
	// primary call's nonempty tool catalog. Native tool output remains required.
	// Child callers created with WithStructuredFinish never inherit this option.
	AllowDeferredFinish bool
	// UsageObserver runs synchronously once per Call, including local failures.
	// A shared observer must be safe for concurrent calls. It receives no content.
	UsageObserver func(AgentCallUsage)
	// Admit runs after validation and before inference. Exact-mode server token
	// counting precedes admission. Its completion must durably settle the
	// reservation; an error is returned without repeating I/O.
	Admit func(context.Context, AgentCallRequest) (context.Context, func(AgentCallUsage) error, error)
}

type AgentCallRequest struct {
	ModelIdentity string
	InputTokens   int
	OutputTokens  int
}

// AgentCallUsage preserves missing-usage provenance, including failed exchanges.
// Attempted means transport dispatch began, not proof the server performed work.
// Estimated output reserves the full requested allowance after an unknown result.
type AgentCallUsage struct {
	InputTokens  int
	OutputTokens int
	Estimated    bool
	Attempted    bool
	Failed       bool
}

// AgentCaller implements the native SDK contract separately from text workflows.
// Task admission, aggregate budgets and inference concurrency belong to its host.
type AgentCaller struct {
	router           *spark.Router
	model            string
	maxTokens        int
	timeout          time.Duration
	options          AgentOptions
	structuredFinish bool
	private          *agentPrivateSession
	preflight        *agentContextPreflight
}

var _ agent.LLMCaller = (*AgentCaller)(nil)

func NewAgentCaller(cfg config.LLMConfig, options AgentOptions) (*AgentCaller, error) {
	return newAgentCaller(cfg, options, nil)
}

// A registry may supply its profile pool without sharing any execution state.
func newAgentCaller(cfg config.LLMConfig, options AgentOptions, transport *http.Transport) (*AgentCaller, error) {
	if cfg.Mode == "managed" && options.Prepare == nil {
		return nil, ErrBackendUnavailable
	}
	if !cfg.Enabled {
		return nil, ErrBackendUnavailable
	}
	resolved, err := cfg.Resolve()
	if err != nil {
		return nil, errors.New("invalid agent model configuration")
	}
	if options.ContextTokens <= resolved.MaxTokens || options.ContextTokens > 2_000_000 {
		return nil, ErrContextLimit
	}
	if options.ContextTokens > resolved.ContextTokens {
		options.ContextTokens = resolved.ContextTokens
	}
	if options.AllowDeferredFinish && !options.RequireExplicitFinish {
		return nil, errors.New("deferred finish requires explicit native completion")
	}
	client := providerHTTPClientWithTransport(resolved.Timeout, transport)
	if options.WrapTransport != nil {
		client.Transport = options.WrapTransport(client.Transport)
	}
	var preflight *agentContextPreflight
	if resolved.ContextPreflight == "llama_cpp" {
		preflight = newAgentContextPreflight(resolved, client.Transport)
		// Exact mode admits only after SDK serialization. A client-wide timer
		// would include that host queue; count and generation own their timers.
		client.Timeout = 0
	}
	client.Transport = sdkContractTransport{base: client.Transport, endpoint: strings.TrimRight(resolved.BaseURL, "/") + "/chat/completions"}
	router, err := spark.NewRouter(context.Background(), spark.RouterConfig{
		Providers:  []spark.ProviderEntry{{Name: "openai", ProviderType: "openai", APIKey: resolved.APIKey, BaseURL: resolved.BaseURL, Models: []string{resolved.Model}}},
		HTTPClient: client, MaxRetries: -1,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, nil)
	if err != nil {
		return nil, errors.New("cannot initialize agent model transport")
	}
	return &AgentCaller{router: router, model: resolved.Model, maxTokens: resolved.MaxTokens, timeout: resolved.Timeout, options: options, private: newAgentPrivateSession(), preflight: preflight}, nil
}

func (p *AgentCaller) ModelIdentity() string { return "openai/" + p.model }

// OutputLimit supplies the same immutable allowance to the host ContextWindow.
func (p *AgentCaller) OutputLimit() int { return p.maxTokens }

// ContextLimit supplies the same immutable configured cap to the native window.
func (p *AgentCaller) ContextLimit() int { return p.options.ContextTokens }

// WithStructuredFinish creates an immutable child connection whose finish
// arguments follow the advertised finite tool schema. The host still owns
// result validation and the native SDK's finish representation. The original
// caller retains its answer-string contract, including concurrent Planner calls.
func (p *AgentCaller) WithStructuredFinish() agent.LLMCaller {
	clone := *p
	clone.structuredFinish = true
	clone.options.RequireExplicitFinish = true
	clone.options.AllowDeferredFinish = false
	clone.private = newAgentPrivateSession()
	return &clone
}

// ClearPrivateContext ends this connection's ephemeral model continuation.
// Native interaction owners call it even when the host ends without finish.
func (p *AgentCaller) ClearPrivateContext() {
	if p != nil && p.private != nil {
		p.private.clear()
	}
}

func (p *AgentCaller) Call(ctx context.Context, request spark.ChatRequest) (response *spark.ChatResponse, callErr error) {
	state := &sdkAgentCallState{structuredFinish: p.structuredFinish}
	var settle func(AgentCallUsage) error
	var release func()
	completed := false
	defer func() {
		if !completed || callErr != nil {
			p.private.abort(state.privateSnapshot)
		}
		if release != nil {
			release()
		}
	}()
	defer func() {
		state.usage.Failed = callErr != nil
		if !state.usage.Attempted {
			state.usage.InputTokens, state.usage.OutputTokens = 0, 0
			state.usage.Estimated = false
		}
		if settle != nil {
			if err := settle(state.usage); err != nil {
				response, callErr = nil, errors.Join(callErr, err)
			}
		}
		if callErr == nil && state.received {
			if err := p.private.commit(state.privateSnapshot, state); err != nil {
				response, callErr = nil, err
			}
		}
		// Bookkeeping releases the host lease even if an observer panics.
		state.usage.Failed = callErr != nil
		if p.options.UsageObserver != nil {
			p.options.UsageObserver(state.usage)
		}
		completed = true
	}()
	if err := ctx.Err(); err != nil {
		if (request.Model == "" || request.Model == p.model) &&
			(request.Protocol == "" || request.Protocol == spark.ProtocolChatCompletions) && request.ModelFamily == "" {
			p.private.cancelContinuation(request.Messages)
		}
		return nil, err
	}
	if request.Model != "" && request.Model != p.model || request.Protocol != "" && request.Protocol != spark.ProtocolChatCompletions || request.ModelFamily != "" || request.MaxTokens < 0 {
		return nil, errors.New("invalid agent model request")
	}
	if request.CallPurpose != spark.CallPurposeDefault && request.CallPurpose != spark.CallPurposeExecutor && request.CallPurpose != spark.CallPurposeRouting && request.CallPurpose != spark.CallPurposeCompaction && request.CallPurpose != spark.CallPurposeSummarization {
		return nil, errors.New("invalid agent call purpose")
	}
	// Never let native Executor defaults choose a larger output allowance.
	if request.MaxTokens == 0 || request.MaxTokens > p.maxTokens {
		request.MaxTokens = p.maxTokens
	}
	request.Model, request.Protocol = p.model, spark.ProtocolChatCompletions
	state.requireFinish = p.options.RequireExplicitFinish && (request.CallPurpose == spark.CallPurposeDefault || request.CallPurpose == spark.CallPurposeExecutor)
	state.allowDeferredFinish = p.options.AllowDeferredFinish && state.requireFinish && !state.structuredFinish
	request, err := prepareAgentRequest(request, state)
	if err != nil {
		return nil, err
	}
	release, err = p.private.acquire(ctx)
	if err != nil {
		p.private.cancelContinuation(request.Messages)
		return nil, err
	}
	state.privateSnapshot, err = p.private.snapshot(request.Messages)
	if err != nil {
		return nil, err
	}
	if state.messageBytes+state.privateSnapshot.bytes > maxPromptBytes || !agentPrivateWireFits(request, state.privateSnapshot) {
		return nil, ErrContextLimit
	}
	counter := spark.NewSimpleTokenCounter()
	inputEstimate := counter.CountMessages(request.Messages) + spark.EstimateToolDefinitions(request.Tools)
	for _, field := range state.privateSnapshot.fields {
		inputEstimate += counter.Count(field.text) + 8
	}
	if p.preflight == nil && !fitsContext(inputEstimate, request.MaxTokens, p.options.ContextTokens) {
		return nil, ErrContextLimit
	}
	if p.options.Prepare != nil {
		if err := p.options.Prepare(ctx); err != nil {
			return nil, err
		}
	}
	state.usage = AgentCallUsage{InputTokens: inputEstimate, OutputTokens: request.MaxTokens, Estimated: true}
	if p.preflight == nil && p.options.Admit != nil {
		var admissionErr error
		ctx, settle, admissionErr = p.options.Admit(ctx, AgentCallRequest{ModelIdentity: p.ModelIdentity(), InputTokens: inputEstimate, OutputTokens: request.MaxTokens})
		if admissionErr != nil {
			return nil, admissionErr
		}
		if ctx == nil || settle == nil {
			return nil, errors.New("invalid agent admission")
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var cancelExact context.CancelFunc
	defer func() {
		if cancelExact != nil {
			cancelExact()
		}
	}()
	if p.preflight == nil {
		var cancelEstimate context.CancelFunc
		ctx, cancelEstimate = context.WithTimeout(ctx, p.timeout)
		defer cancelEstimate()
	}
	if p.preflight != nil {
		// The SDK constructs its wire request only inside Router.Call. Count the
		// completed body, including private continuation, before host admission.
		state.prepareDispatch = func(wire *http.Request, data []byte) (context.Context, error) {
			measurement, err := func() (agentContextMeasurement, error) {
				countCtx, cancelCount := context.WithTimeout(wire.Context(), p.timeout)
				defer cancelCount()
				return p.preflight.count(wire.Clone(countCtx), data)
			}()
			if err != nil {
				return nil, err
			}
			if err := wire.Context().Err(); err != nil {
				return nil, err
			}
			if !fitsContext(measurement.inputTokens, request.MaxTokens, p.options.ContextTokens) {
				return nil, ErrContextLimit
			}
			state.usage.InputTokens = measurement.inputTokens
			admitted := wire.Context()
			if p.options.Admit != nil {
				admitted, settle, err = p.options.Admit(admitted, AgentCallRequest{ModelIdentity: p.ModelIdentity(), InputTokens: measurement.inputTokens, OutputTokens: request.MaxTokens})
				if err != nil {
					return nil, err
				}
				if admitted == nil || settle == nil {
					return nil, errors.New("invalid agent admission")
				}
			}
			if err := admitted.Err(); err != nil {
				return nil, err
			}
			ctx, cancelExact = context.WithTimeout(admitted, p.timeout)
			// A host may queue admission beyond the count timer. Revalidate the
			// observed binding after that wait; drift settles this permit unsent.
			binding, err := p.preflight.binding(wire.Clone(ctx))
			if err != nil {
				return nil, err
			}
			if binding != measurement.binding {
				return nil, errContextPreflightUnavailable
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return ctx, nil
		}
	}
	ctx = context.WithValue(ctx, sdkCallPolicyKey{}, sdkCallPolicy{agent: state})
	response, err = p.router.Call(ctx, request)
	if err != nil {
		if state.dispatchError != nil {
			return nil, state.dispatchError
		}
		if state.failure != nil {
			return nil, providerError(ctx, state.failure)
		}
		return nil, providerError(ctx, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if response == nil || !state.received || response.Model != p.model || response.Message.Role != "assistant" {
		return nil, errors.New("invalid normalized agent response")
	}
	// Return captured fields before SDK whitespace normalization; reasoning never
	// enters native Step history or a host's event stream through this caller.
	response.Message = state.message
	response.Reasoning = ""
	response.Usage = spark.TokenUsage{InputTokens: state.usage.InputTokens, OutputTokens: state.usage.OutputTokens}
	return response, nil
}

func validAgentText(value string, limit int) bool {
	return len(value) <= limit && utf8.ValidString(value) && !strings.ContainsRune(value, '\x00')
}

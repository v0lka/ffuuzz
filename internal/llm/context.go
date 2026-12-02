package llm

// ErrContextLimit retains a safe errors.Is identity without model text,
// endpoint addresses or provider response bodies.
var ErrContextLimit error = &contextLimitError{}

type contextLimitError struct{}

// Estimated and measured calls retain the same configured output headroom.
func fitsContext(inputTokens, outputTokens, contextTokens int) bool {
	return inputTokens+outputTokens <= contextTokens*9/10
}

func (*contextLimitError) Error() string {
	return "agent request exceeds the configured local model context limit"
}

// ModelFailureCode is consumed through an application-owned narrow interface.
func (*contextLimitError) ModelFailureCode() string { return "MODEL_CONTEXT_LIMIT" }

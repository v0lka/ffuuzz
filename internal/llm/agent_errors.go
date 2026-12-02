package llm

// These errors carry only application-owned codes. Provider text and generated
// tool arguments never form part of a public diagnostic.
type agentResponseError struct{ code, message string }

func (e *agentResponseError) Error() string            { return e.message }
func (e *agentResponseError) ModelFailureCode() string { return e.code }

var (
	ErrAgentProtocol         = &agentResponseError{"MODEL_PROTOCOL_INVALID", "Model returned an invalid tool-call response"}
	ErrAgentToolMissing      = &agentResponseError{"MODEL_TOOL_CALL_MISSING", "Model returned no complete tool call"}
	ErrAgentArguments        = &agentResponseError{"MODEL_ARGUMENTS_INVALID", "Model tool arguments did not match the required schema"}
	ErrAgentOutputIncomplete = &agentResponseError{"MODEL_OUTPUT_INCOMPLETE", "Model response ended before completion"}
	ErrAgentRefused          = &agentResponseError{"MODEL_REFUSED", "Model declined the requested operation"}
)

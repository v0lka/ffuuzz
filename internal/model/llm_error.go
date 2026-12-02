package model

// LLMError carries a finite public failure category without upstream text or URLs.
type LLMError struct {
	Code string
}

// ModelFailureCode exposes a closed diagnostic category to application
// consumers without requiring them to depend on the provider implementation.
func (e *LLMError) ModelFailureCode() string {
	switch e.Code {
	case "LLM_AUTH_FAILED":
		return "MODEL_AUTH_FAILED"
	case "LLM_RATE_LIMITED":
		return "MODEL_RATE_LIMITED"
	case "LLM_UNAVAILABLE", "LLM_MODEL_UNAVAILABLE":
		return "MODEL_UNAVAILABLE"
	case "LLM_INPUT_TOO_LARGE":
		return "MODEL_CONTEXT_LIMIT"
	default:
		return "MODEL_REQUEST_REJECTED"
	}
}

func (e *LLMError) Error() string {
	switch e.Code {
	case "LLM_AUTH_FAILED":
		return "LM Studio rejected authentication; check the configured access token"
	case "LLM_RATE_LIMITED":
		return "the model server is limiting requests; try again later"
	case "LLM_UNAVAILABLE":
		return "the local model server is unavailable; check LM Studio"
	case "LLM_MODEL_UNAVAILABLE":
		return "the configured model or API endpoint is unavailable in LM Studio"
	case "LLM_REPORT_TOO_LARGE":
		return "the prepared report would exceed 32 KiB; select fewer findings"
	case "LLM_INPUT_TOO_LARGE":
		return "the prepared input exceeds the model request limit"
	default:
		return "llm provider request failed"
	}
}

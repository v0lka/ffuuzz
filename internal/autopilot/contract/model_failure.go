package contract

// ModelFailure accepts only application-owned categories and always supplies
// fixed display text. A provider's message is never copied into this boundary.
func ModelFailure(code string) *RoleFailure {
	message := ""
	switch code {
	case "MODEL_CONTEXT_LIMIT":
		message = "Configured model context is too small for this request"
	case "MODEL_TOOL_CALL_MISSING":
		message = "Model returned no complete tool call"
	case "MODEL_PROTOCOL_INVALID":
		message = "Model returned an invalid tool-call response"
	case "MODEL_ARGUMENTS_INVALID":
		message = "Model tool arguments did not match the required schema"
	case "MODEL_OUTPUT_INCOMPLETE":
		message = "Model response ended before completion"
	case "MODEL_REFUSED":
		message = "Model declined the requested operation"
	case "MODEL_REQUEST_REJECTED":
		message = "Model server rejected the request; check its server log"
	case "MODEL_UNAVAILABLE":
		message = "Local model server or selected model is unavailable"
	case "MODEL_AUTH_FAILED":
		message = "Model server rejected authentication"
	case "MODEL_RATE_LIMITED":
		message = "Model server is limiting requests"
	default:
		return nil
	}
	return &RoleFailure{Code: code, Message: message}
}

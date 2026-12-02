package autopilot

import (
	"context"
	"errors"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
)

type diagnosticModelFailure string

func (e diagnosticModelFailure) Error() string            { return "PRIVATE_PROVIDER_TEXT" }
func (e diagnosticModelFailure) ModelFailureCode() string { return string(e) }

func TestModelFailureUsesClosedCodesAndPreservesControlPriority(t *testing.T) {
	for _, code := range []string{"MODEL_CONTEXT_LIMIT", "MODEL_TOOL_CALL_MISSING", "MODEL_PROTOCOL_INVALID", "MODEL_ARGUMENTS_INVALID", "MODEL_OUTPUT_INCOMPLETE", "MODEL_REFUSED", "MODEL_REQUEST_REJECTED", "MODEL_UNAVAILABLE", "MODEL_AUTH_FAILED", "MODEL_RATE_LIMITED", "PRIVATE_UNKNOWN_CODE"} {
		err := diagnosticModelFailure(code)
		failure := roleFailure(err, "failed")
		want := code
		if contract.ModelFailure(code) == nil {
			want = "OPERATION_FAILED"
		}
		if failure.Code != want || !validRoleFailure(failure) || strings.Contains(failure.Message, "PRIVATE_") {
			t.Fatal("provider text or unknown code crossed the application boundary", failure)
		}
		if roleFailure(errors.Join(err, context.Canceled), "failed").Code != "INTERRUPTED" || roleFailure(errors.Join(err, contract.ErrBudget), "failed").Code != "BUDGET_EXHAUSTED" {
			t.Fatal("model diagnostics replaced Stop/budget authority", code)
		}
	}
}

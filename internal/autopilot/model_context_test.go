package autopilot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
)

type fixedContextCaller struct {
	factoryCaller
	limit int
}

func (c fixedContextCaller) ContextLimit() int { return c.limit }

func TestRoleModelUsesActualImmutableContextForItsNativeWindow(t *testing.T) {
	for _, test := range []struct {
		name    string
		model   RoleModel
		want    int
		invalid bool
	}{
		{"legacy_fallback", RoleModel{OutputTokens: 1024}, 32768, false},
		{"explicit_model", RoleModel{OutputTokens: 1024, ContextTokens: 8192}, 8192, false},
		{"caller_cap", RoleModel{Caller: fixedContextCaller{limit: 8192}, OutputTokens: 1024}, 8192, false},
		{"same_model_and_caller", RoleModel{Caller: fixedContextCaller{limit: 8192}, ContextTokens: 8192, OutputTokens: 1024}, 8192, false},
		{"mismatched_window", RoleModel{Caller: fixedContextCaller{limit: 8192}, ContextTokens: 32768, OutputTokens: 1024}, 0, true},
		{"output_exhausts_context", RoleModel{ContextTokens: 1024, OutputTokens: 1024}, 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := roleModelContext(test.model, 32768)
			if (err != nil) != test.invalid || got != test.want {
				t.Fatal("native window disagrees with its immutable actual caller", got, err)
			}
		})
	}
}

type contextDiagnosticError struct{}

func (contextDiagnosticError) Error() string            { return "PRIVATE model request/context details" }
func (contextDiagnosticError) ModelFailureCode() string { return "MODEL_CONTEXT_LIMIT" }

func TestModelContextFailurePreservesStopBudgetAndSafePublicCategory(t *testing.T) {
	for _, test := range []struct {
		err          error
		status, want string
	}{
		{fmt.Errorf("wrapped: %w", contextDiagnosticError{}), "failed", "MODEL_CONTEXT_LIMIT"},
		{errors.Join(contextDiagnosticError{}, contract.ErrBudget), "failed", "BUDGET_EXHAUSTED"},
		{errors.Join(contextDiagnosticError{}, context.Canceled), "failed", "INTERRUPTED"},
		{contextDiagnosticError{}, "interrupted", "INTERRUPTED"},
	} {
		failure := roleFailure(test.err, test.status)
		if failure.Code != test.want || !validRoleFailure(failure) || strings.Contains(failure.Message, "PRIVATE") {
			t.Fatal("context diagnostics weakened control precedence or exposed raw detail", failure)
		}
	}
}

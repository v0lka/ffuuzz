package roles

import (
	"bytes"
	"context"
	"errors"
	"slices"

	"ffuuzz/internal/autopilot/contract"
)

// ErrCandidateValidation marks a terminal host preflight failure, preserving
// its cause without exposing that cause in the native correction guidance.
var ErrCandidateValidation = errors.New("role candidate host validation failed")

// The native SDK finish guard can reject an uncommitted candidate with fixed
// guidance. Only effect-free semantic rejection is correctable in this claim;
// authority, cancellation and infrastructure failures end inference immediately.
func (c *runnerCaller) candidateGuard(validate func(context.Context, *contract.RoleResult) error) func(context.Context) error {
	return func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			c.validationErr = err
			return errors.New("role validation stopped")
		}
		err := error(contract.ErrRoleResult)
		if c.candidate != nil {
			candidate := *c.candidate
			candidate.Data = bytes.Clone(candidate.Data)
			candidate.Limitations = slices.Clone(candidate.Limitations)
			candidate.Questions = slices.Clone(candidate.Questions)
			err = safeCandidateValidation(ctx, validate, &candidate)
		}
		if err == nil {
			return nil
		}
		if !semanticCandidateError(err) {
			c.validationErr = errors.Join(ErrCandidateValidation, err)
			return errors.New("role validation stopped")
		}
		c.rejectedResults++
		if c.rejectedResults >= 3 {
			c.validationErr = contract.ErrRoleResult
		}
		// A rejected finish is a host nudge, not accepted assistant/tool
		// history. Drop its orphaned private continuation before the next call.
		if caller, ok := c.caller.(interface{ ClearPrivateContext() }); ok {
			caller.ClearPrivateContext()
		}
		return errors.New(candidateGuidance(c.roleID))
	}
}

// Only a single semantic cause is correctable. Joined failures may also carry
// revoked authority or infrastructure errors and must terminate the invocation.
func semanticCandidateError(err error) bool {
	for depth := 0; err != nil && depth < 16; depth++ {
		if err == contract.ErrRoleResult {
			return true
		}
		err = errors.Unwrap(err)
	}
	return false
}

func safeCandidateValidation(ctx context.Context, validate func(context.Context, *contract.RoleResult) error, candidate *contract.RoleResult) (err error) {
	defer func() {
		if recover() != nil {
			err = contract.ErrInvalid
		}
	}()
	return validate(ctx, candidate)
}

func candidateGuidance(role string) string {
	const prefix = "ROLE_RESULT_REJECTED: Correct the result from observed facts within this same invocation. Do not repeat effects, create new work, invent gaps or change permissions. "
	switch role {
	case "recon":
		return prefix + "Copy operation/exchange refs from the inventory. Coverage and setup dependencies refer to observed operations, not task, snapshot or plan-step IDs. Re-read authorized metadata if needed."
	case "fuzzer":
		return prefix + "Copy owned result_references and observed findings; observe the existing run, never create another campaign."
	case "triage":
		return prefix + "Use observed finding/evidence refs and this invocation's owned attempts; observe existing attempts instead of replaying them."
	default:
		return prefix + "Use only the immutable source's observed findings and completed step results."
	}
}

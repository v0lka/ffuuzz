package autopilot

import (
	"errors"

	"ffuuzz/internal/autopilot/contract"
)

func roleModelContext(model RoleModel, fallback int) (int, error) {
	limit := model.ContextTokens
	if caller, ok := model.Caller.(interface{ ContextLimit() int }); ok {
		current := caller.ContextLimit()
		if limit != 0 && limit != current {
			return 0, contract.ErrRoleUnavailable
		}
		limit = current
	}
	if limit == 0 {
		limit = fallback
	}
	if limit <= model.OutputTokens || limit > 2_000_000 || model.OutputTokens <= 0 {
		return 0, contract.ErrRoleUnavailable
	}
	return limit, nil
}

func safeModelFailure(err error) *contract.RoleFailure {
	var failure interface{ ModelFailureCode() string }
	if !errors.As(err, &failure) {
		return nil
	}
	return contract.ModelFailure(failure.ModelFailureCode())
}

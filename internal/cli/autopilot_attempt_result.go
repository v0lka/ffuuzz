package cli

import (
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
)

// projectAttemptResult translates only successful evaluator observations. A
// failed or incomplete execution must be settled separately with unknown verdict.
// The projection owns its measurements and never retains evaluator pointers.
func projectAttemptResult(result model.ReproductionResult, runs int) (contract.AttemptResult, error) {
	var empty contract.AttemptResult
	if runs < 3 || runs > 20 || result.Runs != runs || len(result.Samples) > 128 {
		return empty, contract.ErrInvalid
	}
	switch result.ErrorCode {
	case "":
	case "REPLAY_FAILED", "CANCELED", "STATISTICS_UNAVAILABLE":
		return empty, contract.ErrRoleUnavailable
	default:
		return empty, contract.ErrInvalid
	}
	projected := contract.AttemptResult{
		CompletionReason: "completed", Runs: result.Runs,
		CompletedRuns: result.CompletedRuns, MatchedRuns: result.MatchedRuns,
		HealthyControls: result.HealthyControls,
	}
	switch result.Verdict {
	case "confirmed":
		projected.Verdict = "reproduced"
	case "not_reproduced":
		projected.Verdict = "not_reproduced"
	case "unstable_control", "baseline_server_error", "comparison_limit":
		projected.Verdict, projected.DetectorReason = "inconclusive", result.Verdict
	case "incomplete":
		return empty, contract.ErrRoleUnavailable
	default:
		return empty, contract.ErrInvalid
	}
	if result.Samples != nil {
		projected.Samples = make([]contract.AttemptSample, len(result.Samples))
	}
	for i, sample := range result.Samples {
		switch sample.Role {
		case "candidate", "control_before", "control_after":
		default:
			return empty, contract.ErrInvalid
		}
		switch sample.Outcome {
		case "response", "server_error", "timeout", "transport_error", "unreached", "cancelled":
		default:
			return empty, contract.ErrInvalid
		}
		projected.Samples[i] = contract.AttemptSample{
			Run: sample.Run, Role: sample.Role, Outcome: sample.Outcome,
			HTTPStatus: sample.HTTPStatus, ObservedMs: sample.ObservedMs,
			BodySHA256: sample.BodySHA256,
		}
		if sample.Matched != nil {
			value := *sample.Matched
			projected.Samples[i].Matched = &value
		}
	}
	if !contract.ValidAttemptResult(contract.AttemptCompleted, runs, projected) {
		return empty, contract.ErrInvalid
	}
	return projected, nil
}

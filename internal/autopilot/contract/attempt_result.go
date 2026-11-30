package contract

import (
	"encoding/hex"
	"encoding/json"
)

// ValidAttemptResult is shared by command and storage boundaries. Cancellation
// and failed/incomplete execution cannot become a negative detector verdict.
func ValidAttemptResult(state AttemptState, runs int, result AttemptResult) bool {
	if result.Runs != runs || runs < 1 || runs > 20 || result.CompletedRuns < 0 || result.CompletedRuns > runs || result.MatchedRuns < 0 || result.MatchedRuns > result.CompletedRuns || result.HealthyControls < 0 || result.HealthyControls > 2*runs || len(result.Samples) > 128 {
		return false
	}
	// Historical results omit this field. New inconclusive observations retain
	// only the evaluator's finite reason, separately from execution completion.
	if result.DetectorReason != "" {
		if state != AttemptCompleted || result.Verdict != "inconclusive" {
			return false
		}
		switch result.DetectorReason {
		case "unstable_control", "baseline_server_error", "comparison_limit":
		default:
			return false
		}
	}
	switch state {
	case AttemptCompleted:
		if result.CompletionReason != "completed" || result.ErrorCode != "" {
			return false
		}
		switch result.Verdict {
		case "reproduced":
			if result.MatchedRuns == 0 || result.CompletedRuns != runs {
				return false
			}
		case "not_reproduced":
			// Existing detectors may require a majority of matching runs. Keep
			// their factual count without replacing that detector's criterion.
			if result.CompletedRuns != runs {
				return false
			}
		case "inconclusive":
		default:
			return false
		}
	case AttemptCancelled:
		if result.Verdict != "unknown" || result.CompletionReason != "cancelled" {
			return false
		}
	case AttemptInterrupted:
		if result.Verdict != "unknown" || result.CompletionReason != "process_interrupted" {
			return false
		}
	case AttemptFailed:
		if result.Verdict != "unknown" || result.CompletionReason != "failed" {
			return false
		}
	case AttemptReserved, AttemptRunning, AttemptUnknown:
		if result.Verdict != "unknown" || result.CompletionReason != "" || result.ErrorCode != "" {
			return false
		}
	default:
		return false
	}
	if result.ErrorCode != "" && !attemptToken(result.ErrorCode, 64) {
		return false
	}
	for _, sample := range result.Samples {
		if sample.Run < 1 || sample.Run > runs || !attemptToken(sample.Role, 32) || !attemptToken(sample.Outcome, 64) || sample.HTTPStatus != 0 && (sample.HTTPStatus < 100 || sample.HTTPStatus > 599) || sample.ObservedMs < 0 || sample.ObservedMs > 24*60*60*1000 || sample.BodySHA256 != "" && !attemptDigest(sample.BodySHA256) {
			return false
		}
	}
	raw, err := json.Marshal(result)
	return err == nil && len(raw) <= MaxAttemptResultBytes
}

func attemptToken(value string, limit int) bool {
	if len(value) == 0 || len(value) > limit {
		return false
	}
	for _, ch := range value {
		if ch != '_' && (ch < 'a' || ch > 'z') && (ch < 'A' || ch > 'Z') && (ch < '0' || ch > '9') {
			return false
		}
	}
	return true
}

func attemptDigest(value string) bool {
	raw, err := hex.DecodeString(value)
	return err == nil && len(raw) == 32 && hex.EncodeToString(raw) == value
}

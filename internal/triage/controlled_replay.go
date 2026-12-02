package triage

import (
	"errors"

	"ffuuzz/internal/model"
)

// A local limit in preparation also makes the target observation unavailable.
func responseCaptureError(results []model.ExchangeResult) error {
	for _, result := range results {
		if result.ResponseCaptureLimited() || errors.Is(result.Err, model.ErrResponseCaptureIncomplete) {
			if result.Err != nil {
				return result.Err
			}
			return model.ErrResponseMemory
		}
	}
	return nil
}

// Unknown parsing failures stay inconclusive without claiming a proven local limit.
func responseCaptureVerdict(err error) string {
	if errors.Is(err, model.ErrResponseCaptureIncomplete) {
		return "incomplete"
	}
	if errors.Is(err, model.ErrResponseMemory) || errors.Is(err, model.ErrResponseHeadersTooLarge) {
		return "comparison_limit"
	}
	return ""
}

// replayPrefix isolates mutable requests and keeps only exchanges needed to reach the target.
func replayPrefix(s model.RecordingSession, idx int, stopRedirect bool) model.RecordingSession {
	s.Entries = append([]model.Exchange(nil), s.Entries[:idx+1]...)
	for i := range s.Entries {
		s.Entries[i] = model.CloneExchange(s.Entries[i])
	}
	if stopRedirect {
		ex := &s.Entries[idx]
		if ex.ReplayState == nil {
			ex.ReplayState = &model.ReplayState{}
		}
		ex.ReplayState.StopRedirect = true
	}
	s.EntryCount = len(s.Entries)
	return s
}

// compareControlled counts only complete control/candidate/control comparisons.
func compareControlled(runs int, observe func(int, string) (bool, error)) (completed, healthy, matched int, err error) {
	for run := 1; run <= runs; run++ {
		var outcomes [3]bool
		for i, role := range [...]string{"control_before", "candidate", "control_after"} {
			outcomes[i], err = observe(run, role)
			if err != nil {
				return
			}
		}
		completed++
		before, candidate, after := outcomes[0], outcomes[1], outcomes[2]
		if before && after {
			healthy++
			if candidate {
				matched++
			}
		}
	}
	return
}

package engine

import "ffuuzz/internal/model"

// Keep bounded measurement metadata; response bytes remain in private artifacts.
func reproductionEvidence(e any) model.ReproductionResult {
	var r model.ReproductionResult
	switch v := e.(type) {
	case *model.TimeoutEvidence:
		if v == nil {
			return model.ReproductionResult{Verdict: "incomplete"}
		}
		r.Verdict, r.Runs, r.CompletedRuns, r.MatchedRuns = v.Verdict, v.Runs, v.CompletedRuns, v.MatchedRuns
		for _, s := range v.Samples {
			// Count usable control observations, including a healthy half of an incomplete pair.
			if s.Role != "candidate" && s.Outcome == "response" {
				r.HealthyControls++
			}
			r.Samples = append(r.Samples, model.ReproductionSample{Run: s.Run, Role: s.Role, Outcome: s.Outcome, HTTPStatus: s.HTTPStatus, ObservedMs: s.ObservedMs})
		}
	case *model.ServerErrorEvidence:
		if v == nil {
			return model.ReproductionResult{Verdict: "incomplete"}
		}
		r.Verdict, r.Runs, r.CompletedRuns, r.MatchedRuns = v.Verdict, v.Runs, v.CompletedRuns, v.MatchedRuns
		for _, s := range v.Samples {
			// Count usable control observations, including a healthy half of an incomplete pair.
			if s.Role != "candidate" && s.Outcome == "response" {
				r.HealthyControls++
			}
			r.Samples = append(r.Samples, model.ReproductionSample{Run: s.Run, Role: s.Role, Outcome: s.Outcome, HTTPStatus: s.HTTPStatus, ObservedMs: s.ObservedMs, BodySHA256: s.BodySHA256})
		}
	case *model.FormalEvidence:
		if v == nil {
			return model.ReproductionResult{Verdict: "incomplete"}
		}
		r.Verdict, r.Runs, r.CompletedRuns, r.MatchedRuns = v.Verdict, v.Runs, v.CompletedRuns, v.MatchedRuns
		for _, s := range v.Samples {
			// Count usable control observations, including a healthy half of an incomplete pair.
			if s.Role != "candidate" && s.Outcome == "response" && s.HTTPStatus < 500 {
				r.HealthyControls++
			}
			// A separate scalar keeps private response captures out of the public snapshot.
			var matched *bool
			if s.Role == "candidate" {
				value := s.Matched
				matched = &value
			}
			r.Samples = append(r.Samples, model.ReproductionSample{Run: s.Run, Role: s.Role, Outcome: s.Outcome, HTTPStatus: s.HTTPStatus, ObservedMs: s.ObservedMs, BodySHA256: s.BodySHA256, Matched: matched})
		}
	}
	return r
}

// A negative needs comparable controls; missing evidence is inconclusive.
func reproductionStatus(confirmed bool, verdict string) model.ReproduceStatus {
	if confirmed {
		return model.ReproduceConfirmed
	}
	switch verdict {
	case "not_reproduced":
		return model.ReproduceNotReproduced
	default:
		return model.ReproduceInconclusive
	}
}

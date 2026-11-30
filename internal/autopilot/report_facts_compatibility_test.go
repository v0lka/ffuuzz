package autopilot

import (
	"testing"

	"ffuuzz/internal/autopilot/contract"
)

func TestReportFactsPreservesLegacyDigestWithoutContinuations(t *testing.T) {
	// This digest comes from the pre-continuation report envelope. Existing
	// report seals must remain readable after adding optional history fields.
	const legacy = "d766aa94687e99521d5c42edb43c8446b989cf4bf4bee3457bb4e28791a050b2"
	doc := contract.Document{Task: contract.Task{Goal: "Legacy captured task", GoalVersion: 1, Limits: contract.DefaultLimits()}}
	if got := reportFactsSHA(doc); got != legacy {
		t.Fatalf("legacy report digest changed: %s", got)
	}
	doc.Continuations = map[string]contract.StepContinuation{}
	if got := reportFactsSHA(doc); got != legacy {
		t.Fatalf("empty continuation history changed legacy digest: %s", got)
	}
	doc.Task.PlanningMode = contract.PlanningModeSavedAnalysis
	if got := reportFactsSHA(doc); got == legacy {
		t.Fatal("saved analysis intent was excluded from report provenance")
	}
	doc.Task.PlanningMode = ""
	doc.Continuations["continued-step"] = contract.StepContinuation{}
	if got := reportFactsSHA(doc); got == legacy {
		t.Fatal("nonempty continuation history was excluded from report provenance")
	}
}

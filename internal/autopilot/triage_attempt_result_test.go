package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
)

func triageAttemptResultFixture(t *testing.T, claimed bool) (fixture, *attemptMemoryStore, *admissionStore, *TriageHost, RoleBinding, *contract.ReproductionAttempt) {
	t.Helper()
	f, ledger, budget, req := attemptTrafficFoundation(t)
	record, err := f.service.ReserveReproductionAttempt(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if claimed {
		record, err = f.service.ClaimReproductionAttempt(context.Background(), AttemptRequest{Command: f.cmd("triage-result/claim"), AttemptID: record.ID})
		if err != nil {
			t.Fatal(err)
		}
	}
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	d := view.Document.Delegations[req.DelegationID]
	input, err := roles.ParseInput("triage", d.Execution.Input)
	if err != nil {
		t.Fatal(err)
	}
	binding := RoleBinding{TaskID: f.id, DelegationID: d.ID, StepID: d.StepID, PlanVersion: d.PlanVersion, RoleID: "triage", Input: *input}
	source := req.Source
	attempts, err := NewAttemptHost(f.service, AttemptPorts{Prepare: func(context.Context, contract.ReproductionAttempt) (AttemptRunner, error) {
		t.Error("result verification or cleanup started preparation")
		return nil, contract.ErrRoleUnavailable
	}})
	if err != nil {
		t.Fatal(err)
	}
	host, err := NewActiveTriageHost(f.service, TriagePorts{
		Input: func(context.Context, RoleBinding) (TriageInputInfo, error) {
			return TriageInputInfo{FindingRefs: []string{source.FindingID}, RunRefs: []string{source.OccurrenceRunID}}, nil
		},
		Detail: func(context.Context, RoleBinding, string) (TriageFindingDetail, error) {
			return TriageFindingDetail{FindingRef: source.FindingID, RunRefs: []string{source.OccurrenceRunID}, Type: "SERVER_ERROR", HistoricalStatus: "CONFIRMED", Severity: "HIGH"}, nil
		},
		Evidence: func(context.Context, RoleBinding, string) (TriageFindingEvidence, error) {
			return TriageFindingEvidence{FindingRef: source.FindingID, EvidenceRef: source.EvidenceID, RunRefs: []string{source.OccurrenceRunID}, ArtifactRef: source.ArtifactID, ArtifactRunRef: source.ArtifactRunID, ArtifactSHA256: source.ArtifactSHA256, ArtifactSizeBytes: source.ArtifactSizeBytes, ArtifactState: "READY", State: "ready", Payload: json.RawMessage(`{"schema_version":1,"redacted":true}`)}, nil
		},
		Source: func(_ context.Context, _ RoleBinding, finding, run string) (contract.AttemptSource, error) {
			if finding != source.FindingID || run != source.OccurrenceRunID {
				return contract.AttemptSource{}, contract.ErrPermission
			}
			return source, nil
		},
	}, attempts)
	if err != nil {
		t.Fatal(err)
	}
	return f, ledger, budget, host, binding, record
}

func triageAttemptCandidate(t *testing.T, record *contract.ReproductionAttempt) *contract.RoleResult {
	t.Helper()
	return &contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Reviewed the selected evidence and owned observation", Limitations: []string{}, Questions: []string{}, Data: factoryJSON(t, roles.TriageData{
		FindingRefs: []string{record.Source.FindingID}, EvidenceRefs: []string{record.Source.EvidenceID}, AttemptRefs: []string{record.ID},
		Assessments: []roles.Assessment{{FindingRef: record.Source.FindingID, EvidenceRefs: []string{record.Source.EvidenceID}, Interpretation: "The immutable evidence and journal observation need application review."}},
	})}
}

func triageAttemptComplete(t *testing.T, f fixture, record *contract.ReproductionAttempt, state contract.AttemptState, result contract.AttemptResult) *contract.ReproductionAttempt {
	t.Helper()
	saved, err := f.service.CompleteReproductionAttempt(context.Background(), CompleteAttemptRequest{AttemptRequest: AttemptRequest{Command: f.cmd("triage-result/complete"), AttemptID: record.ID}, ClaimID: record.ClaimID, State: state, Result: result})
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

func TestTriageAttemptResultUsesActualCompletedFacts(t *testing.T) {
	for _, verdict := range []string{"reproduced", "not_reproduced"} {
		t.Run(verdict, func(t *testing.T) {
			f, _, _, host, binding, record := triageAttemptResultFixture(t, true)
			result := attemptHostNegativeResult(record.Runs)
			result.Verdict = verdict
			if verdict == "reproduced" {
				result.MatchedRuns = 1
			}
			record = triageAttemptComplete(t, f, record, contract.AttemptCompleted, result)
			if record.Source.ArtifactRunID == record.Source.OccurrenceRunID {
				t.Fatal("fixture does not distinguish artifact and occurrence runs")
			}
			if err := host.ValidateResult(context.Background(), binding, triageAttemptCandidate(t, record)); err != nil {
				t.Fatal("owned completed observation rejected", err)
			}
			after, err := f.service.GetReproductionAttempt(context.Background(), f.id, record.ID)
			if err != nil || !attemptSettlementFactsEqual(record.Result, after.Result) || after.Source != record.Source {
				t.Fatal("result validation changed journal facts", after, err)
			}
		})
	}
}

func TestTriageAttemptResultRequiresIncompleteOutcomeForUnresolvedObservations(t *testing.T) {
	for _, mode := range []string{"running", "inconclusive", "failed", "cancelled", "interrupted"} {
		t.Run(mode, func(t *testing.T) {
			f, _, _, host, binding, record := triageAttemptResultFixture(t, true)
			switch mode {
			case "inconclusive":
				record = triageAttemptComplete(t, f, record, contract.AttemptCompleted, contract.AttemptResult{Verdict: "inconclusive", CompletionReason: "completed", DetectorReason: "unstable_control", Runs: record.Runs})
			case "failed", "cancelled", "interrupted":
				state := contract.AttemptFailed
				reason := "failed"
				switch mode {
				case "cancelled":
					state, reason = contract.AttemptCancelled, "cancelled"
				case "interrupted":
					state, reason = contract.AttemptInterrupted, "process_interrupted"
				}
				record = triageAttemptComplete(t, f, record, state, contract.AttemptResult{Verdict: "unknown", CompletionReason: reason, Runs: record.Runs})
			}
			candidate := triageAttemptCandidate(t, record)
			if err := host.ValidateResult(context.Background(), binding, candidate); err == nil {
				t.Fatal("unresolved observation accepted as ready", mode)
			}
			candidate.Outcome, candidate.Limitations = "partial", []string{"The requested verification has no conclusive completed observation."}
			if err := host.ValidateResult(context.Background(), binding, candidate); err != nil {
				t.Fatal("explicit incomplete result lost its actual owned observation", mode, err)
			}
		})
	}
}

func TestTriageAttemptResultCannotHideOrInventOwnedReferences(t *testing.T) {
	for _, mode := range []string{"omitted", "foreign", "missing_finding", "missing_evidence", "changed_snapshot", "changed_evidence", "changed_artifact_run", "changed_size", "invalid_measurements", "evidence_artifact", "evidence_artifact_run", "evidence_size"} {
		t.Run(mode, func(t *testing.T) {
			f, ledger, _, host, binding, record := triageAttemptResultFixture(t, true)
			record = triageAttemptComplete(t, f, record, contract.AttemptCompleted, attemptHostNegativeResult(record.Runs))
			candidate := triageAttemptCandidate(t, record)
			candidate.Outcome, candidate.Limitations = "partial", []string{"The record remains visible even in an incomplete analysis."}
			decoded, _ := roles.DecodeData("triage", candidate.Data)
			data := decoded.(*roles.TriageData)
			switch mode {
			case "omitted":
				data.AttemptRefs = []string{}
			case "foreign":
				data.AttemptRefs = []string{uuid.NewString()}
			case "missing_finding":
				data.FindingRefs, data.Assessments = []string{}, []roles.Assessment{}
			case "missing_evidence":
				data.EvidenceRefs, data.Assessments[0].EvidenceRefs = []string{}, []string{}
			case "changed_snapshot":
				record.Source.SnapshotID = uuid.NewString()
			case "changed_evidence":
				record.Source.EvidenceID = uuid.NewString()
			case "changed_artifact_run":
				record.Source.ArtifactRunID = uuid.NewString()
			case "changed_size":
				record.Source.ArtifactSizeBytes++
			case "invalid_measurements":
				record.Result.CompletedRuns = record.Runs + 1
			case "evidence_artifact", "evidence_artifact_run", "evidence_size":
				original := host.ports.Evidence
				host.ports.Evidence = func(ctx context.Context, binding RoleBinding, finding string) (TriageFindingEvidence, error) {
					evidence, err := original(ctx, binding, finding)
					switch mode {
					case "evidence_artifact":
						evidence.ArtifactRef = uuid.NewString()
					case "evidence_artifact_run":
						evidence.ArtifactRunRef = uuid.NewString()
					case "evidence_size":
						evidence.ArtifactSizeBytes++
					}
					return evidence, err
				}
			}
			ledger.mu.Lock()
			ledger.records[record.ID] = copyJSON(*record)
			ledger.mu.Unlock()
			candidate.Data = factoryJSON(t, data)
			if err := host.ValidateResult(context.Background(), binding, candidate); err == nil {
				t.Fatal("ungrounded or hidden attempt accepted", mode)
			}
		})
	}
}

func TestTriageAttemptReadyWaitsForTerminalOwnerTail(t *testing.T) {
	f, _, _, host, binding, record := triageAttemptResultFixture(t, true)
	record = triageAttemptComplete(t, f, record, contract.AttemptCompleted, attemptHostNegativeResult(record.Runs))
	key := f.id + "/" + record.ID
	run := &attemptLifecycle{active: true, cancel: func() {}, done: make(chan struct{})}
	f.service.mu.Lock()
	f.service.attemptRuns = map[string]*attemptLifecycle{key: run}
	f.service.mu.Unlock()
	release := sync.OnceFunc(func() {
		f.service.mu.Lock()
		delete(f.service.attemptRuns, key)
		close(run.done)
		f.service.mu.Unlock()
	})
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	entered := make(chan struct{})
	source := host.ports.Source
	host.ports.Source = func(ctx context.Context, binding RoleBinding, finding, run string) (contract.AttemptSource, error) {
		close(entered)
		return source(ctx, binding, finding, run)
	}
	candidate := triageAttemptCandidate(t, record)
	done := make(chan error, 1)
	go func() { done <- host.ValidateResult(ctx, binding, candidate) }()
	attemptHostAwait(t, entered, "role result did not reach its journal source check")
	select {
	case err := <-done:
		t.Fatal("role completion preceded its actual owner exit", err)
	case <-time.After(20 * time.Millisecond):
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal("completed owner did not release role completion", err)
		}
	case <-ctx.Done():
		t.Fatal("role completion did not observe owner exit")
	}
}

func TestTriageAttemptReadyRejectsUnacknowledgedRetainedFacts(t *testing.T) {
	f, _, _, host, binding, record := triageAttemptResultFixture(t, true)
	record = triageAttemptComplete(t, f, record, contract.AttemptCompleted, attemptHostNegativeResult(record.Runs))
	if !f.service.retainAttemptSettlement(executedAttemptRequest(f.id, record), record.State, record.Result) {
		t.Fatal("matching safe facts were not retained")
	}
	if err := host.ValidateResult(context.Background(), binding, triageAttemptCandidate(t, record)); !errors.Is(err, contract.ErrRoleResult) {
		t.Fatal("ready bypassed pending metadata acknowledgement", err)
	}
}

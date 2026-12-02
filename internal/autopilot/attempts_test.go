package autopilot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
)

type attemptMemoryStore struct {
	base                           *memoryStore
	mu                             sync.Mutex
	records                        map[string]contract.ReproductionAttempt
	failBefore, loseAcknowledgment bool
}

func (m *attemptMemoryStore) SaveAttempt(ctx context.Context, in contract.AttemptWrite) (contract.Receipt, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failBefore {
		return contract.Receipt{}, contract.ErrLimit
	}
	m.base.mu.Lock()
	oldReceipt, exists := m.base.keys[in.Write.Receipt.KeyHash]
	m.base.mu.Unlock()
	if exists {
		if oldReceipt.Fingerprint != in.Write.Receipt.Fingerprint {
			return contract.Receipt{}, contract.ErrConflict
		}
		return oldReceipt, nil
	}
	old, exists := m.records[in.Attempt.ID]
	if in.Create && exists || !in.Create && (!exists || old.State != in.ExpectedState || old.ClaimID != in.ExpectedClaimID) {
		return contract.Receipt{}, contract.ErrConflict
	}
	if !in.Create && old.State.Terminal() && !reflect.DeepEqual(old, in.Attempt) {
		return contract.Receipt{}, contract.ErrConflict
	}
	r, err := m.base.Save(ctx, in.Write)
	if err != nil {
		return contract.Receipt{}, err
	}
	m.records[in.Attempt.ID] = copyJSON(in.Attempt)
	if m.loseAcknowledgment {
		m.loseAcknowledgment = false
		return contract.Receipt{}, context.DeadlineExceeded
	}
	return r, nil
}

func (m *attemptMemoryStore) GetAttempt(_ context.Context, taskID, id string) (*contract.ReproductionAttempt, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	record, exists := m.records[id]
	if !exists || record.Owner.TaskID != taskID {
		return nil, contract.ErrNotFound
	}
	clone := copyJSON(record)
	return &clone, nil
}

func (m *attemptMemoryStore) ListAttempts(_ context.Context, taskID string, limit, offset int) ([]contract.ReproductionAttempt, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	all := []contract.ReproductionAttempt{}
	for _, record := range m.records {
		if record.Owner.TaskID == taskID {
			all = append(all, copyJSON(record))
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ID < all[j].ID })
	offset = min(offset, len(all))
	return all[offset:min(offset+limit, len(all))], nil
}

func attemptFoundation(t *testing.T) (fixture, *attemptMemoryStore, ReserveAttemptRequest) {
	t.Helper()
	f := foundation(t, true, 2)
	ledger := &attemptMemoryStore{base: f.store, records: map[string]contract.ReproductionAttempt{}}
	f.service.attempts = ledger
	triageID, sourceID := uuid.NewString(), uuid.NewString()
	source := contract.AttemptSource{SnapshotID: uuid.NewString(), EvidenceID: uuid.NewString(), FindingID: uuid.NewString(), CampaignID: uuid.NewString(), OccurrenceRunID: uuid.NewString(), ArtifactID: uuid.NewString(), ArtifactRunID: uuid.NewString(), ArtifactSHA256: strings.Repeat("a", 64), ArtifactSizeBytes: 1234}
	input := roles.Input{SchemaVersion: 1, TaskID: f.id, StepID: f.steps[1].ID, PlanVersion: 1, RoleID: "triage", Objective: "Review selected historical evidence", ConstraintsRef: f.constraints, Input: roles.RoleInput{Sources: []roles.Source{{Kind: "step_result", ID: sourceID}}}}
	inputRaw, _ := json.Marshal(input)
	inputSum := sha256.Sum256(inputRaw)
	fuzzerData, _ := json.Marshal(roles.FuzzerData{CampaignRefs: []string{source.CampaignID}, RunRefs: []string{source.OccurrenceRunID}, OperationRefs: []string{uuid.NewString()}, StatisticsRefs: []string{source.OccurrenceRunID}, FindingRefs: []string{source.FindingID}, CompletionCondition: "run_terminal"})
	f.store.mu.Lock()
	v := f.store.docs[f.id]
	f.steps[0].Role, f.steps[0].Status = "fuzzer", "completed"
	f.steps[1].Role, f.steps[1].Status = "triage", "running"
	for i := range f.steps {
		v.Document.Steps[f.steps[i].ID] = f.steps[i]
		v.Document.Plans[0].Steps[i] = f.steps[i]
	}
	v.Document.Delegations[sourceID] = contract.Delegation{ID: sourceID, StepID: f.steps[0].ID, PlanVersion: 1, Epoch: f.service.epoch, Status: "completed", Execution: &contract.DelegationExecution{RoleID: "fuzzer"}, Result: &contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Data: fuzzerData}}
	v.Document.Delegations[triageID] = contract.Delegation{ID: triageID, StepID: f.steps[1].ID, PlanVersion: 1, Epoch: f.service.epoch, Status: "running", Execution: &contract.DelegationExecution{RoleID: "triage", Input: inputRaw, InputSHA256: hex.EncodeToString(inputSum[:])}}
	v.Document.FuzzerSteps = map[string]contract.FuzzerStep{f.steps[0].ID: {StepID: f.steps[0].ID, CampaignID: source.CampaignID, RunID: source.OccurrenceRunID}}
	f.store.docs[f.id] = v
	f.store.mu.Unlock()
	bundle := attemptBundle{SchemaVersion: 1, TaskID: f.id, StepID: f.steps[1].ID, PlanVersion: 1, ConstraintsRef: f.constraints, Input: TriageInputInfo{FindingRefs: []string{source.FindingID}, RunRefs: []string{source.OccurrenceRunID}}, Evidence: []TriageFindingEvidence{{EvidenceRef: source.EvidenceID, FindingRef: source.FindingID, RunRefs: []string{source.OccurrenceRunID}, ArtifactRef: source.ArtifactID, ArtifactRunRef: source.ArtifactRunID, ArtifactSHA256: source.ArtifactSHA256, ArtifactSizeBytes: source.ArtifactSizeBytes, ArtifactState: "READY", State: "ready"}}}
	bundle.Sources = append(bundle.Sources, struct {
		SourceRef          string `json:"source_ref"`
		CampaignRef        string `json:"campaign_ref"`
		RunRef             string `json:"run_ref"`
		PendingObservation bool   `json:"pending_observation"`
	}{SourceRef: sourceID, CampaignRef: source.CampaignID, RunRef: source.OccurrenceRunID})
	raw, _ := json.Marshal(bundle)
	if err := f.service.PutSnapshot(context.Background(), contract.Snapshot{ID: source.SnapshotID, TaskID: f.id, Kind: "triage_evidence", Content: raw, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := f.service.GetSnapshot(context.Background(), f.id, source.SnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	source.SnapshotSHA256 = snapshot.SHA256
	return f, ledger, ReserveAttemptRequest{Command: f.cmd("attempt/reserve"), DelegationID: triageID, Source: source, Runs: 3}
}

func TestAttemptReservationAtomicallyLinksAndRetriesWithoutSource(t *testing.T) {
	f, ledger, req := attemptFoundation(t)
	ledger.loseAcknowledgment = true
	if _, err := f.service.ReserveReproductionAttempt(context.Background(), req); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("lost acknowledgement missing", err)
	}
	f.store.mu.Lock()
	delete(f.store.snapshots, f.id+req.Source.SnapshotID)
	f.store.mu.Unlock()
	first, err := f.service.ReserveReproductionAttempt(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if first.State != contract.AttemptReserved || first.Result.Verdict != "unknown" || first.ClaimID != "" || first.Source.ArtifactRunID == first.Source.OccurrenceRunID {
		t.Fatal(first)
	}
	v, _ := f.service.Get(context.Background(), f.id)
	if !attemptOwned(&v.Document, first) || len(v.Document.Actions) != 1 || len(v.Document.Resources) != 1 || len(ledger.records) != 1 {
		t.Fatal("reservation lost atomic links", v.Document.Actions, v.Document.Resources)
	}
	retry, err := f.service.ReserveReproductionAttempt(context.Background(), req)
	if err != nil || !reflect.DeepEqual(first, retry) {
		t.Fatal(first, retry, err)
	}
	req.Runs++
	if _, err := f.service.ReserveReproductionAttempt(context.Background(), req); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("samekey changed request", err)
	}
}

func TestAttemptAdmissionRejectsInvalidSourceAndHasNoPartialLinks(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*ReserveAttemptRequest)
	}{
		{"otherfinding", func(r *ReserveAttemptRequest) { r.Source.FindingID = uuid.NewString() }},
		{"otherrun", func(r *ReserveAttemptRequest) { r.Source.OccurrenceRunID = uuid.NewString() }},
		{"otherartifactrun", func(r *ReserveAttemptRequest) { r.Source.ArtifactRunID = r.Source.OccurrenceRunID }},
		{"otherdigest", func(r *ReserveAttemptRequest) { r.Source.SnapshotSHA256 = strings.Repeat("b", 64) }},
		{"otherdelegation", func(r *ReserveAttemptRequest) { r.DelegationID = uuid.NewString() }},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, ledger, req := attemptFoundation(t)
			test.change(&req)
			if _, err := f.service.ReserveReproductionAttempt(context.Background(), req); err == nil {
				t.Fatal("invalidsourceaccepted")
			}
			v, _ := f.service.Get(context.Background(), f.id)
			if len(v.Document.Actions) != 0 || len(v.Document.Resources) != 0 || len(ledger.records) != 0 {
				t.Fatal("failed reserve retainedpartiallinks")
			}
		})
	}
	f, ledger, req := attemptFoundation(t)
	ledger.failBefore = true
	if _, err := f.service.ReserveReproductionAttempt(context.Background(), req); !errors.Is(err, contract.ErrLimit) {
		t.Fatal(err)
	}
	v, _ := f.service.Get(context.Background(), f.id)
	if len(v.Document.Actions) != 0 || len(v.Document.Resources) != 0 || len(ledger.records) != 0 {
		t.Fatal("atomicadmissionfailurechangedtask")
	}
}

func TestAttemptUnknownOriginalRunIsUnavailableAndLedgerFencesFalseSettlement(t *testing.T) {
	f, _, req := attemptFoundation(t)
	missing := req
	missing.Source.ArtifactRunID = ""
	if _, err := f.service.ReserveReproductionAttempt(context.Background(), missing); !errors.Is(err, contract.ErrExecutionInputsUnavailable) {
		t.Fatal("unknown original provenance was admitted", err)
	}
	record, err := f.service.ReserveReproductionAttempt(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	// Even an incorrectly settled generic projection cannot settle the ledger.
	f.store.mu.Lock()
	v := f.store.docs[f.id]
	action := v.Document.Actions[record.Owner.ActionID]
	action.Status = "completed"
	v.Document.Actions[action.ID] = action
	for id, resource := range v.Document.Resources {
		resource.Status = "terminal"
		v.Document.Resources[id] = resource
	}
	for id, delegation := range v.Document.Delegations {
		delegation.Status = "completed"
		v.Document.Delegations[id] = delegation
	}
	f.store.docs[f.id] = v
	f.store.mu.Unlock()
	if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("false-finalize"), State: contract.Partial}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("generic links concealed the outstanding ledger", err)
	}
}

func TestAttemptExactClaimCancellationAndImmutableCompletion(t *testing.T) {
	f, _, req := attemptFoundation(t)
	ctx := context.Background()
	reserved, err := f.service.ReserveReproductionAttempt(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := f.service.ClaimReproductionAttempt(ctx, AttemptRequest{Command: f.cmd("attempt/claim"), AttemptID: reserved.ID})
	if err != nil || claimed.State != contract.AttemptRunning || !validID(claimed.ClaimID) {
		t.Fatal(claimed, err)
	}
	cancelled, err := f.service.CancelReproductionAttempt(ctx, AttemptRequest{Command: f.cmd("attempt/cancel"), AttemptID: reserved.ID})
	if err != nil || !cancelled.CancelRequested || cancelled.State != contract.AttemptRunning || cancelled.Result.Verdict != "unknown" {
		t.Fatal(cancelled, err)
	}
	finish := CompleteAttemptRequest{AttemptRequest: AttemptRequest{Command: f.cmd("attempt/complete"), AttemptID: reserved.ID}, ClaimID: uuid.NewString(), State: contract.AttemptCancelled, Result: contract.AttemptResult{Verdict: "unknown", CompletionReason: "cancelled", Runs: 3}}
	if _, err := f.service.CompleteReproductionAttempt(ctx, finish); !errors.Is(err, contract.ErrOwnership) {
		t.Fatal("foreignclaimaccepted", err)
	}
	finish.ClaimID = claimed.ClaimID
	completed, err := f.service.CompleteReproductionAttempt(ctx, finish)
	if err != nil || completed.State != contract.AttemptCancelled {
		t.Fatal(completed, err)
	}
	retry, err := f.service.CompleteReproductionAttempt(ctx, finish)
	if err != nil || !reflect.DeepEqual(completed, retry) {
		t.Fatal("completion retry changedhistory", err)
	}
	finish.Command = f.cmd("attempt/replace-result")
	finish.State = contract.AttemptCompleted
	finish.Result = contract.AttemptResult{Verdict: "not_reproduced", CompletionReason: "completed", Runs: 3, CompletedRuns: 3}
	if _, err := f.service.CompleteReproductionAttempt(ctx, finish); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("terminalhistorychanged", err)
	}
}

func TestAttemptClaimRequiresCurrentLiveOwningDelegation(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*contract.Document, string)
	}{
		{"finishedrole", func(d *contract.Document, id string) {
			r := d.Delegations[id]
			r.Status = "completed"
			d.Delegations[id] = r
		}},
		{"replacementplan", func(d *contract.Document, _ string) { d.Task.PlanVersion++ }},
		{"wrongprofile", func(d *contract.Document, id string) {
			r := d.Delegations[id]
			r.Execution.RoleID = "recon"
			d.Delegations[id] = r
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, _, req := attemptFoundation(t)
			record, err := f.service.ReserveReproductionAttempt(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			f.store.mu.Lock()
			v := f.store.docs[f.id]
			test.change(&v.Document, req.DelegationID)
			f.store.docs[f.id] = v
			f.store.mu.Unlock()
			if _, err := f.service.ClaimReproductionAttempt(context.Background(), AttemptRequest{Command: f.cmd("claim"), AttemptID: record.ID}); !errors.Is(err, contract.ErrPermission) {
				t.Fatal("endedroleclaimed", err)
			}
		})
	}
}

func TestAttemptWaitCancellationAndStopPreserveExactHistory(t *testing.T) {
	f, ledger, req := attemptFoundation(t)
	ctx := context.Background()
	record, err := f.service.ReserveReproductionAttempt(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := f.service.Get(ctx, f.id)
	wait, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := f.service.WaitReproductionAttempt(wait, WaitAttemptRequest{TaskID: f.id, AttemptID: record.ID, Wait: time.Second}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	after, _ := f.service.Get(ctx, f.id)
	if before.Document.Task.Revision != after.Document.Task.Revision {
		t.Fatal("observercancellationwroteattempt")
	}
	if _, err := f.service.SettleAction(ctx, SettleRequest{Command: f.cmd("forged-settlement"), EntityID: record.Owner.ActionID, Status: "completed"}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("genericsettlementbypassedledger", err)
	}
	if _, err := f.service.Stop(ctx, f.cmd("stop")); err != nil {
		t.Fatal(err)
	}
	stopped, err := f.service.GetReproductionAttempt(ctx, f.id, record.ID)
	if err != nil || stopped.ID != record.ID || stopped.State != contract.AttemptCancelled || stopped.Result.Verdict != "unknown" {
		t.Fatal(stopped, err)
	}
	retry, err := f.service.ReserveReproductionAttempt(ctx, req)
	if err != nil || retry.ID != record.ID || len(ledger.records) != 1 {
		t.Fatal("retryafterStopallocatedattempt", retry, err)
	}
	if _, err := f.service.GetReproductionAttempt(ctx, uuid.NewString(), record.ID); !errors.Is(err, contract.ErrNotFound) {
		t.Fatal("foreigntaskreadattempt", err)
	}
}

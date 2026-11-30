package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

func TestWorkspaceProjectionIsExplicitAndObservationIsReadOnly(t *testing.T) {
	f := foundation(t, false, 1)
	f.store.mu.Lock()
	v := f.store.docs[f.id]
	v.Document.Task.Epoch = "PRIVATE_EPOCH"
	v.Document.Task.ConstraintsRef = f.constraints
	v.Document.Steps[f.steps[0].ID] = contract.Step{ID: f.steps[0].ID, Role: "recon", Input: json.RawMessage(`{"secret":"PRIVATE_INPUT"}`)}
	v.Document.Delegations["delegation"] = contract.Delegation{ID: "delegation", StepID: f.steps[0].ID, Epoch: "PRIVATE_EPOCH", Execution: &contract.DelegationExecution{ClaimID: "PRIVATE_CLAIM", Input: []byte("PRIVATE_INPUT")}}
	v.Document.Actions["action"] = contract.Action{RequestKey: "PRIVATE_KEY"}
	v.Document.PlannerTurns = map[string]contract.PlannerTurn{"turn": {ID: "turn", KeyHash: "PRIVATE_HASH", ClaimID: "PRIVATE_CLAIM", Epoch: "PRIVATE_EPOCH", Status: "completed", Reply: "<script>inert text</script>"}}
	v.Document.ReportSeal = &contract.ReportSeal{Body: []byte("PRIVATE_SEAL")}
	f.store.docs[f.id] = v
	f.store.mu.Unlock()
	w := &Workspace{service: f.service} // Reads cannot depend on execution ports.
	for range 3 {
		observed, err := w.Observe(context.Background(), f.id, 0)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(observed)
		if strings.Contains(string(raw), "PRIVATE_") {
			t.Fatal("private authority escaped projection", string(raw))
		}
		if observed.Watermark != 1 || observed.Snapshot.Watermark != 1 || len(observed.Events) != 1 || len(observed.Snapshot.Turns) != 1 {
			t.Fatal("inconsistent observation", observed)
		}
	}
	current, err := f.service.Get(context.Background(), f.id)
	if err != nil || current.Document.Task.Revision != 1 || current.Document.LastSeq != 1 {
		t.Fatal("observation dispatched work", current, err)
	}
}

func TestWorkspaceReplayResetAndIndependentStopLatch(t *testing.T) {
	f := foundation(t, false, 1)
	f.store.mu.Lock()
	v := f.store.docs[f.id]
	v.Document.LastSeq = 200
	v.Document.Task.Revision = 200
	v.Document.Events = []contract.Event{{Seq: 199, Revision: 199, Kind: "old"}, {Seq: 200, Revision: 200, Kind: "new"}}
	f.store.docs[f.id] = v
	f.store.mu.Unlock()
	w := &Workspace{service: f.service}
	for _, cursor := range []int64{0, 197, 201} {
		o, err := w.Observe(context.Background(), f.id, cursor)
		if err != nil || !o.Reset || len(o.Events) != 0 || o.Snapshot.Task.Revision != 200 {
			t.Fatal(o, err)
		}
	}
	o, err := w.Observe(context.Background(), f.id, 199)
	if err != nil || o.Reset || len(o.Events) != 1 || o.Events[0].Seq != 200 {
		t.Fatal(o, err)
	}
	if err := f.store.RequestStop(context.Background(), f.id); err != nil {
		t.Fatal(err)
	}
	o, err = w.Observe(context.Background(), f.id, 200)
	if err != nil || !o.Snapshot.StopRequested || o.Watermark != 200 || len(o.Events) != 0 {
		t.Fatal("Stop must be visible without a new event", o, err)
	}
}

type workspaceAckStore struct {
	*memoryStore
	lose bool
}

func (s *workspaceAckStore) Save(ctx context.Context, write contract.Write) (contract.Receipt, error) {
	r, err := s.memoryStore.Save(ctx, write)
	if err == nil && s.lose {
		s.lose = false
		return contract.Receipt{}, errors.New("lost acknowledgement")
	}
	return r, err
}
func TestWorkspaceConfigureLostAcknowledgementKeepsFrozenInputs(t *testing.T) {
	f := foundation(t, false, 0)
	f.store.mu.Lock()
	old := f.store.docs[f.id]
	old.Document.Task.CreatedAt = time.Now().Add(-48 * time.Hour)
	f.store.docs[f.id] = old
	f.store.mu.Unlock()
	store := &workspaceAckStore{memoryStore: f.store}
	f.service.store = store
	calls := 0
	w := &Workspace{service: f.service, importInputs: func(ctx context.Context, task, inventory, constraints string, selected []string, expires time.Time) (string, error) {
		calls++
		if !expires.After(time.Now()) || expires.After(time.Now().Add(24*time.Hour)) {
			t.Fatal("configuration did not retain a fresh bounded cutoff")
		}
		err := f.service.PutSnapshot(ctx, contract.Snapshot{ID: inventory, TaskID: task, Kind: "input", Content: []byte(`{"frozen":true}`), ExpiresAt: expires})
		return inventory, err
	}}
	req := contract.AutopilotConfigureRequest{ExpectedRevision: 1, RecordingIDs: []string{uuid.NewString()}, Scope: contract.AutopilotScope{Targets: []contract.AutopilotTarget{{Origin: "http://fixture.test", AllowPaths: []string{"/"}, ExcludePaths: []string{}, Methods: []string{"GET"}}}, Credentials: []contract.AutopilotCredential{}, Redirects: "none"}}
	key := uuid.NewString()
	store.lose = true
	if _, err := w.Configure(context.Background(), f.id, key, req); err == nil {
		t.Fatal("missing unknown acceptance")
	}
	first, err := w.Configure(context.Background(), f.id, key, req)
	if err != nil || !first.Accepted || first.Receipt == nil || calls != 1 {
		t.Fatal("retry recaptured mutable input", first, calls, err)
	}
	req.RecordingIDs = []string{uuid.NewString()}
	if _, err := w.Configure(context.Background(), f.id, key, req); !errors.Is(err, contract.ErrConflict) || calls != 1 {
		t.Fatal("altered retry accepted or imported", calls, err)
	}
	snapshot, err := w.Get(context.Background(), f.id)
	if err != nil || snapshot.Scope == nil || snapshot.Scope.AllowFuzzing || snapshot.Scope.AllowReproduction {
		t.Fatal(snapshot, err)
	}
}

func TestWorkspacePolicyUsesHostCapabilityCeiling(t *testing.T) {
	scope := contract.AutopilotScope{Targets: []contract.AutopilotTarget{{Origin: "https://fixture.test", AllowPaths: []string{"/api"}, ExcludePaths: []string{}, Methods: []string{"GET"}}}, Credentials: []contract.AutopilotCredential{}, Redirects: "none"}
	raw, err := workspacePolicy(scope)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"start_campaign"`) || strings.Contains(string(raw), `"reproduce_finding"`) {
		t.Fatal("unapproved effects granted")
	}
	scope.AllowFuzzing = true
	scope.AllowReproduction = true
	raw, err = workspacePolicy(scope)
	if err != nil || !strings.Contains(string(raw), `"start_campaign"`) || !strings.Contains(string(raw), `"reproduce_finding"`) {
		t.Fatal(string(raw), err)
	}
	scope.Targets[0].Origin = "https://user:secret@fixture.test"
	if _, err := workspacePolicy(scope); !errors.Is(err, contract.ErrInvalid) {
		t.Fatal("credential-bearing origin accepted", err)
	}
}

func TestWorkspaceCreateReceiptSurvivesUnavailableBackend(t *testing.T) {
	f := foundation(t, false, 0)
	w := &Workspace{service: f.service}
	req := contract.AutopilotCreateRequest{Goal: "Retain the accepted task", BackendID: "disabled-after-restart"}
	key := uuid.NewString()
	first, err := w.Create(context.Background(), key, req)
	if err != nil || first.Receipt == nil {
		t.Fatal(first, err)
	}
	second, err := w.Create(context.Background(), key, req)
	if err != nil || second.Receipt == nil || *first.Receipt != *second.Receipt {
		t.Fatal("metadata retry depends on model availability", second, err)
	}
}

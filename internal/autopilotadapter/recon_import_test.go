package autopilotadapter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/autopilot/recon"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"strings"
	"sync"
	"testing"
	"time"
)

func reconScope(t *testing.T) *policy.Policy {
	t.Helper()
	scope, err := policy.Parse([]byte(`{"schema_version":1,"targets":[{"origin":"http://fixture.test","allow_paths":["/users"],"exclude_paths":["/users/admin"],"methods":["GET"]}],"credentials":[],"tools":{"recon":["inspect_inputs","get_endpoint_tree"]},"redirects":"none"}`))
	if err != nil {
		t.Fatal(err)
	}
	return scope
}

func TestAutopilotReconImportProjectsBeforePublishingAndKeepsGroups(t *testing.T) {
	recordingID, taskID, snapshotID, constraintsRef := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	metadata := contract.ReconMetadata{Recordings: []contract.ReconRecording{{ID: recordingID, Kind: "independent", Scheme: "http", Host: "fixture.test", Port: 80, EntryCount: 4}}, Exchanges: []contract.ReconExchange{
		{ID: uuid.NewString(), RecordingID: recordingID, Sequence: 0, Method: "GET", Path: "/users/123", Status: 200},
		{ID: uuid.NewString(), RecordingID: recordingID, Sequence: 1, Method: "GET", Path: "/users/456", Status: 200},
		{ID: uuid.NewString(), RecordingID: recordingID, Sequence: 2, Method: "GET", Path: "/users/PRIVATE_EMAIL", Status: 200},
		{ID: uuid.NewString(), RecordingID: recordingID, Sequence: 3, Method: "GET", Path: "/users/admin", Status: 403},
	}}
	m, err := buildReconManifest(taskID, snapshotID, constraintsRef, []string{recordingID}, metadata, reconScope(t))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(m)
	if strings.Contains(string(raw), "PRIVATE") || strings.Contains(string(raw), "/users") || strings.Contains(string(raw), "/admin") || len(m.Operations) != 3 || len(m.Exchanges) != 4 || !m.Recordings[0].Complete || len(m.Gaps) != 1 || m.Gaps[0].Code != "outside_scope" {
		t.Fatal("projection leaked literals, merged unrelated operations, or lost scope", string(raw))
	}
	if m.Exchanges[0].OperationID != m.Exchanges[1].OperationID || m.Exchanges[0].OperationID == m.Exchanges[2].OperationID || !m.Exchanges[0].InScope || m.Exchanges[3].InScope {
		t.Fatal("operation grouping or exact scope lost", m.Exchanges)
	}
	if _, err := recon.ParseManifest(raw); err != nil {
		t.Fatal(err)
	}
	metadata.Recordings[0].Kind = "scenario"
	metadata.Recordings[0].EntryCount = 5
	m, err = buildReconManifest(taskID, snapshotID, constraintsRef, []string{recordingID}, metadata, reconScope(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range m.Operations {
		if o.Usable {
			t.Fatal("truncated scenario marked usable")
		}
	}
}

type reconMetadataFixture struct {
	value contract.ReconMetadata
	calls int
}

func (r *reconMetadataFixture) ReadReconMetadata(_ context.Context, ids []string) (contract.ReconMetadata, error) {
	r.calls++
	if len(ids) != 1 || ids[0] != r.value.Recordings[0].ID {
		return contract.ReconMetadata{}, contract.ErrPermission
	}
	return r.value, nil
}

type importSnapshotStore struct {
	contract.Store
	mu            sync.Mutex
	view          contract.View
	snapshots     map[string]contract.Snapshot
	failInventory bool
	writes        []string
}

func (s *importSnapshotStore) Get(ctx context.Context, task string) (*contract.View, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if task != s.view.Document.Task.ID {
		return nil, contract.ErrNotFound
	}
	raw, err := json.Marshal(s.view)
	if err != nil {
		return nil, err
	}
	var out contract.View
	err = json.Unmarshal(raw, &out)
	return &out, err
}
func (s *importSnapshotStore) GetSnapshot(ctx context.Context, task, id string) (*contract.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.snapshots[id]
	if !ok || v.TaskID != task {
		return nil, contract.ErrNotFound
	}
	v.Content = append([]byte{}, v.Content...)
	return &v, nil
}
func (s *importSnapshotStore) PutSnapshot(_ context.Context, snapshot contract.Snapshot, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failInventory && snapshot.Kind == "input" {
		return contract.ErrLimit
	}
	if _, ok := s.snapshots[snapshot.ID]; ok {
		return contract.ErrConflict
	}
	snapshot.Content = append([]byte{}, snapshot.Content...)
	s.snapshots[snapshot.ID] = snapshot
	s.writes = append(s.writes, snapshot.Kind)
	return nil
}
func importJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// Random identities are only for tests that do not exercise command retry.
func autopilotImportInputs(ctx context.Context, service *autopilot.TaskService, reader contract.ReconMetadataReader, task, constraints string, recordings []string, expires time.Time) (string, error) {
	return ImportReconInputsAt(ctx, service, reader, task, uuid.NewString(), constraints, recordings, expires)
}

type executionImportReader struct {
	reconMetadataFixture
	recordings     []contract.ExecutionRecording
	executionCalls int
	executionError error
}

func (r *executionImportReader) ReadReconExecution(context.Context, []string) (contract.ReconMetadata, []contract.ExecutionRecording, error) {
	r.executionCalls++
	return r.value, r.recordings, r.executionError
}

func executionImportFixture(t *testing.T) (*autopilot.TaskService, *importSnapshotStore, *executionImportReader, string, string) {
	t.Helper()
	task, constraints, recording, exchange := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	policyJSON := reconScope(t).CanonicalJSON()
	digest := sha256.Sum256(policyJSON)
	store := &importSnapshotStore{view: contract.View{Document: contract.Document{Task: contract.Task{ID: task, State: contract.Planning}}}, snapshots: map[string]contract.Snapshot{constraints: {ID: constraints, TaskID: task, Kind: "constraints", Content: policyJSON, SHA256: hex.EncodeToString(digest[:]), Available: true, ExpiresAt: time.Now().Add(48 * time.Hour)}}}
	service, err := autopilot.New(store, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := service.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	payload := model.Exchange{RequestID: "ARBITRARY_PRIVATE_REQUEST", Request: model.RequestData{Method: "GET", Path: "/users/PRIVATE_PATH", Query: "secret=PRIVATE_QUERY", Headers: map[string][]string{"Authorization": {"PRIVATE_AUTH"}}, BodyB64: "AP8="}, Response: model.ResponseData{Status: 200}}
	rawExchange, _ := json.Marshal(payload)
	exchangeSHA := sha256.Sum256(rawExchange)
	session, _ := json.Marshal(model.RecordingSession{ID: recording, Kind: model.RecordingIndependent, Target: model.TargetInfo{Scheme: "http", Host: "fixture.test", Port: 80}, EntryCount: 1, Entries: []model.Exchange{payload}})
	reader := &executionImportReader{reconMetadataFixture: reconMetadataFixture{value: contract.ReconMetadata{Recordings: []contract.ReconRecording{{ID: recording, Kind: "independent", Scheme: "http", Host: "fixture.test", Port: 80, EntryCount: 1}}, Exchanges: []contract.ReconExchange{{ID: exchange, RecordingID: recording, Sequence: 0, Method: "GET", Path: payload.Request.Path, Status: 200}}}}, recordings: []contract.ExecutionRecording{{ID: recording, Kind: "independent", Session: session, ExchangeIDs: []string{exchange}, ExchangeSequences: []int{0}, ExchangeSHA256: []string{hex.EncodeToString(exchangeSHA[:])}}}}
	return service, store, reader, task, constraints
}

func TestAutopilotPrivateExecutionImportIsFrozenBoundedAndHidden(t *testing.T) {
	service, store, reader, task, constraints := executionImportFixture(t)
	before := time.Now()
	ref, err := autopilotImportInputs(context.Background(), service, reader, task, constraints, []string{reader.value.Recordings[0].ID}, before.Add(48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(store.writes) != 2 || store.writes[0] != "execution_input" || store.writes[1] != "input" {
		t.Fatal("private input was not published before the manifest", store.writes)
	}
	inventory, err := service.GetSnapshot(context.Background(), task, ref)
	if err != nil {
		t.Fatal(err)
	}
	m, err := recon.ParseManifest(inventory.Content)
	if err != nil || m.ExecutionRef == "" || strings.Contains(string(inventory.Content), "PRIVATE") || strings.Contains(string(inventory.Content), "AP8=") {
		t.Fatal("private bytes escaped model inventory", m, err)
	}
	private, err := service.GetSnapshot(context.Background(), task, m.ExecutionRef)
	if err != nil || private.Kind != "execution_input" || private.SHA256 != m.ExecutionSHA256 || private.ExpiresAt.After(before.Add(24*time.Hour+time.Second)) {
		t.Fatal("private source binding/retention lost", private, err)
	}
	bundle, err := contract.ParseExecutionInput(private.Content)
	if err != nil || bundle.TaskID != task || bundle.InventoryID != ref || bundle.ConstraintsRef != constraints || !strings.Contains(string(bundle.Recordings[0].Session), "PRIVATE_AUTH") {
		t.Fatal(bundle, err)
	}
	reader.recordings = nil // Source edits/deletion cannot trigger another lookup.
	reader.value = contract.ReconMetadata{}
	again, err := service.GetSnapshot(context.Background(), task, m.ExecutionRef)
	if err != nil || string(again.Content) != string(private.Content) || reader.executionCalls != 1 || reader.calls != 0 {
		t.Fatal("frozen bytes changed or mutable reader reused", err)
	}
	host, err := recon.New(service)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := host.Tools(context.Background(), task, roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: ref}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range bound {
		page, err := tool.Execute(context.Background(), importJSON(t, map[string]any{"snapshot_id": ref, "offset": 0, "limit": 16}))
		if err != nil || strings.Contains(page.Content, "PRIVATE") || strings.Contains(page.Content, "AP8=") {
			t.Fatal("model reader leaked private source", err)
		}
		if _, err := tool.Execute(context.Background(), importJSON(t, map[string]any{"snapshot_id": m.ExecutionRef, "offset": 0, "limit": 16})); !errors.Is(err, contract.ErrPermission) {
			t.Fatal("model read private execution snapshot", err)
		}
	}
	if _, err := host.Tools(context.Background(), task, roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: m.ExecutionRef}}}); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("private source accepted as inventory", err)
	}
}

func TestReconImportRetryRejectsExpiredOrCorruptPrivateCaptureWithoutRecapture(t *testing.T) {
	for _, scenario := range []string{"expired", "corrupt"} {
		t.Run(scenario, func(t *testing.T) {
			service, store, reader, task, constraints := executionImportFixture(t)
			inventory := uuid.NewString()
			selected := []string{reader.value.Recordings[0].ID}
			expires := time.Now().Add(time.Hour)
			store.failInventory = true
			if _, err := ImportReconInputsAt(context.Background(), service, reader, task, inventory, constraints, selected, expires); !errors.Is(err, contract.ErrLimit) {
				t.Fatal(err)
			}
			privateID := uuid.NewSHA1(uuid.MustParse(inventory), []byte("execution")).String()
			private := store.snapshots[privateID]
			if private.ID != privateID || reader.executionCalls != 1 {
				t.Fatal("derived capture identity lost", privateID, reader.executionCalls)
			}
			if scenario == "expired" {
				private.ExpiresAt = time.Now().Add(-time.Hour)
			} else {
				private.Content = []byte("changed after capture")
			}
			store.snapshots[privateID] = private
			store.failInventory = false
			if _, err := ImportReconInputsAt(context.Background(), service, reader, task, inventory, constraints, selected, expires); !errors.Is(err, contract.ErrConflict) {
				t.Fatal("invalid capture was replaced", err)
			}
			if reader.executionCalls != 1 || reader.calls != 0 || len(store.writes) != 1 {
				t.Fatal("retry recaptured or fell back to mutable metadata", reader.executionCalls, reader.calls, store.writes)
			}
		})
	}
}

func TestAutopilotExecutionImportFailurePublishesNoInventory(t *testing.T) {
	service, store, reader, task, constraints := executionImportFixture(t)
	store.failInventory = true
	if _, err := autopilotImportInputs(context.Background(), service, reader, task, constraints, []string{reader.value.Recordings[0].ID}, time.Now().Add(time.Hour)); !errors.Is(err, contract.ErrLimit) {
		t.Fatal(err)
	}
	privateCount := 0
	for _, snapshot := range store.snapshots {
		if snapshot.Kind == "input" {
			t.Fatal("partially published input became selectable")
		}
		if snapshot.Kind == "execution_input" {
			privateCount++
		}
	}
	if privateCount != 1 || len(store.view.Document.Task.InputRefs) != 0 {
		t.Fatal("failure activated input or discarded provenance")
	}
}

func TestAutopilotExecutionCaptureCannotBindAnotherMetadataVersion(t *testing.T) {
	service, store, reader, task, constraints := executionImportFixture(t)
	reader.value.Exchanges[0].Path = "/users/CHANGED_BETWEEN_CAPTURE"
	if _, err := autopilotImportInputs(context.Background(), service, reader, task, constraints, []string{reader.value.Recordings[0].ID}, time.Now().Add(time.Hour)); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("different inventory and private versions were linked", err)
	}
	if len(store.snapshots) != 1 {
		t.Fatal("mismatched source published retained inputs")
	}
}

func TestAutopilotUnavailableExecutionStillAllowsReadOnlyRecon(t *testing.T) {
	service, store, reader, task, constraints := executionImportFixture(t)
	reader.executionError = contract.ErrExecutionInputsUnavailable
	reader.value.Recordings[0].Kind = "unclassified"
	ref, err := autopilotImportInputs(context.Background(), service, reader, task, constraints, []string{reader.value.Recordings[0].ID}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := service.GetSnapshot(context.Background(), task, ref)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := recon.ParseManifest(snapshot.Content)
	if err != nil || manifest.ExecutionRef != "" || manifest.ExecutionSHA256 != "" || len(manifest.Gaps) == 0 || len(store.snapshots) != 2 || reader.calls != 1 || reader.executionCalls != 1 {
		t.Fatal("read-only source was lost or fabricated as executable", manifest, err)
	}
}

func TestAutopilotCorruptExecutionCannotBecomeReadOnlyFallback(t *testing.T) {
	service, store, reader, task, constraints := executionImportFixture(t)
	reader.executionError = contract.ErrInvalid
	if _, err := autopilotImportInputs(context.Background(), service, reader, task, constraints, []string{reader.value.Recordings[0].ID}, time.Now().Add(time.Hour)); !errors.Is(err, contract.ErrInvalid) {
		t.Fatal(err)
	}
	if reader.calls != 0 || len(store.snapshots) != 1 {
		t.Fatal("corruption silently became another source version")
	}
}

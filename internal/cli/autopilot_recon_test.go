package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/autopilot/recon"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/db"
	"ffuuzz/internal/model"
)

// Test-only imports that do not exercise stable retry identity.
func autopilotImportInputs(ctx context.Context, service *autopilot.TaskService, reader contract.ReconMetadataReader, taskID, constraintsRef string, recordingIDs []string, expiresAt time.Time) (string, error) {
	return autopilotImportInputsAt(ctx, service, reader, taskID, uuid.NewString(), constraintsRef, recordingIDs, expiresAt)
}

// Keep legacy fixture calls on the actual production callback.
func autopilotImportInputsAt(ctx context.Context, service *autopilot.TaskService, reader contract.ReconMetadataReader, taskID, snapshotID, constraintsRef string, recordingIDs []string, expiresAt time.Time) (string, error) {
	return autopilotInputImporter(service, reader)(ctx, taskID, snapshotID, constraintsRef, recordingIDs, expiresAt)
}

// Build planner fixtures through the importer, keeping manifest internals private.
func testReconManifest(t *testing.T, taskID, snapshotID, constraintsRef string, selected []string, metadata contract.ReconMetadata, scope *policy.Policy) (*recon.Manifest, error) {
	t.Helper()
	raw := scope.CanonicalJSON()
	digest := sha256.Sum256(raw)
	store := &reconImportStore{rolePipelineStore: &rolePipelineStore{view: contract.View{Document: contract.Document{Task: contract.Task{ID: taskID, State: contract.Planning}}}, snapshots: map[string]contract.Snapshot{constraintsRef: {ID: constraintsRef, TaskID: taskID, Kind: "constraints", Content: raw, SHA256: hex.EncodeToString(digest[:]), Available: true, ExpiresAt: time.Now().Add(time.Hour)}}}}
	service, err := autopilot.New(store, func(context.Context) error { return nil })
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() {
		if err := service.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	_, err = autopilotInputImporter(service, &reconMetadataFixture{value: metadata})(context.Background(), taskID, snapshotID, constraintsRef, selected, time.Now().Add(time.Hour))
	if err != nil {
		return nil, err
	}
	snapshot, err := service.GetSnapshot(context.Background(), taskID, snapshotID)
	if err != nil {
		return nil, err
	}
	return recon.ParseManifest(snapshot.Content)
}

func reconScope(t *testing.T) *policy.Policy {
	t.Helper()
	scope, err := policy.Parse([]byte(`{"schema_version":1,"targets":[{"origin":"http://fixture.test","allow_paths":["/users"],"exclude_paths":["/users/admin"],"methods":["GET"]}],"credentials":[],"tools":{"recon":["inspect_inputs","get_endpoint_tree"]},"redirects":"none"}`))
	if err != nil {
		t.Fatal(err)
	}
	return scope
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

type reconImportStore struct{ *rolePipelineStore }

func (s *reconImportStore) PutSnapshot(_ context.Context, snapshot contract.Snapshot, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.snapshots[snapshot.ID]; exists {
		return contract.ErrConflict
	}
	s.snapshots[snapshot.ID] = snapshot
	return nil
}

func TestAutopilotReconTrustedImportIsImmutableAndNotAutoSelected(t *testing.T) {
	taskID, constraintsID, recordingID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	scope := reconScope(t)
	raw := scope.CanonicalJSON()
	digest := sha256.Sum256(raw)
	store := &reconImportStore{rolePipelineStore: &rolePipelineStore{view: contract.View{Document: contract.Document{Task: contract.Task{ID: taskID, State: contract.Planning}}}, snapshots: map[string]contract.Snapshot{constraintsID: {ID: constraintsID, TaskID: taskID, Kind: "constraints", Content: raw, SHA256: hex.EncodeToString(digest[:]), Available: true, ExpiresAt: time.Now().Add(time.Hour)}}}}
	service, err := autopilot.New(store, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := service.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	reader := &reconMetadataFixture{value: contract.ReconMetadata{Recordings: []contract.ReconRecording{{ID: recordingID, Kind: "independent", Scheme: "http", Host: "fixture.test", Port: 80, EntryCount: 1}}, Exchanges: []contract.ReconExchange{{ID: uuid.NewString(), RecordingID: recordingID, Sequence: 0, Method: "GET", Path: "/users/PRIVATE_PATH", Status: 200}}}}
	snapshotID, err := autopilotImportInputs(context.Background(), service, reader, taskID, constraintsID, []string{recordingID}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := service.GetSnapshot(context.Background(), taskID, snapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(snapshot.Content), "PRIVATE_PATH") {
		t.Fatal("private path escaped inventory")
	}
	reader.value.Exchanges[0].Path = "/users/MUTATED_SOURCE"
	observed, err := service.GetSnapshot(context.Background(), taskID, snapshotID)
	if err != nil || string(snapshot.Content) != string(observed.Content) || reader.calls != 1 {
		t.Fatal("snapshot reread mutable source", err)
	}
	if store.view.Document.Task.ConstraintsRef != "" || store.view.Document.Task.PlanVersion != 0 {
		t.Fatal("import activated a plan or permissions")
	}
	store.view.Document.Task.ConstraintsRef = constraintsID
	ports, err := autopilotReconPorts(service)
	if err != nil {
		t.Fatal(err)
	}
	binding := autopilot.RoleBinding{TaskID: taskID, RoleID: "recon", Input: roles.Input{ConstraintsRef: constraintsID, Input: roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: snapshotID}}}}}
	bound, err := ports.Tools(context.Background(), binding)
	if err != nil || len(bound) != 2 {
		t.Fatal(bound, err)
	}
	store.view.Document.Task.ConstraintsRef = uuid.NewString()
	if _, err := bound[0].Execute(context.Background(), rolePipelineJSON(t, map[string]any{"snapshot_id": snapshotID, "offset": 0, "limit": 16})); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("bound reader reused stale scope facts", err)
	}
	store.view.Document.Task.ConstraintsRef = constraintsID
	store.view.Document.Task.StartedAt = time.Now()
	if _, err := autopilotImportInputs(context.Background(), service, reader, taskID, constraintsID, []string{recordingID}, time.Now().Add(time.Hour)); !errors.Is(err, contract.ErrConflict) || reader.calls != 1 {
		t.Fatal("poststart import was admitted", err)
	}
}

func TestLiveAutopilotReconSnapshotSurvivesMutableRecording(t *testing.T) {
	dsn := os.Getenv("FFUUZZ_FIX_TEST_DSN")
	if dsn == "" {
		if os.Getenv("FFUUZZ_REQUIRE_DB_TESTS") == "1" {
			t.Fatal("disposable PostgreSQL configuration required")
		}
		t.Skip("disposable PostgreSQL required")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/ffuuzz_fixes_acceptance" {
		t.Fatal("dedicated local acceptance database required")
	}
	database, err := db.Open(dsn, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := context.Background()
	service, err := autopilot.New(db.NewAutopilotStore(database.DB), func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := service.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	created, err := service.Create(ctx, autopilot.CreateRequest{Key: uuid.NewString(), Goal: "Inspect selected local fixture", BackendID: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	taskID := created.TaskID
	recordingID := uuid.NewString()
	t.Cleanup(func() {
		for _, q := range []struct{ query, id string }{{`DELETE FROM autopilot_tasks WHERE id=$1`, taskID}, {`DELETE FROM recordings WHERE id=$1`, recordingID}} {
			if _, err := database.DB.Exec(q.query, q.id); err != nil {
				t.Error(err)
			}
		}
	})
	constraintsID := uuid.NewString()
	if err := service.PutSnapshot(ctx, contract.Snapshot{ID: constraintsID, TaskID: taskID, Kind: "constraints", Content: reconScope(t).CanonicalJSON(), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	recordings := database.NewRecordingStore(zerolog.Nop())
	if _, err := recordings.Upsert(ctx, model.RecordingSession{ID: recordingID, Kind: model.RecordingIndependent, SchemaVersion: 1, CreatedAt: time.Now(), Target: model.TargetInfo{Scheme: "http", Host: "fixture.test", Port: 80, Path: "/users"}, Entries: []model.Exchange{{RequestID: "ARBITRARY_NON_UUID_REQUEST_ID", StartedAt: time.Now(), Request: model.RequestData{Method: "GET", Path: "/users/PRIVATE_CAPTURED_PATH", Query: "token=PRIVATE_QUERY", Headers: map[string][]string{"Authorization": {"PRIVATE_AUTH"}}, BodyB64: "cHJpdmF0ZQ=="}, Response: model.ResponseData{Status: 200, BodyB64: "cHJpdmF0ZQ=="}}}}); err != nil {
		t.Fatal(err)
	}
	snapshotID, err := autopilotImportInputs(ctx, service, recordings, taskID, constraintsID, []string{recordingID}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := service.GetSnapshot(ctx, taskID, snapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(snapshot.Content), "PRIVATE") || strings.Contains(string(snapshot.Content), "ARBITRARY_NON_UUID") || strings.Contains(string(snapshot.Content), "cHJpdmF0ZQ") {
		t.Fatal("private captured bytes escaped inventory")
	}
	manifest, err := recon.ParseManifest(snapshot.Content)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.ExecutionRef == "" {
		t.Fatal("production import omitted retained execution bytes")
	}
	private, err := service.GetSnapshot(ctx, taskID, manifest.ExecutionRef)
	if err != nil || private.SHA256 != manifest.ExecutionSHA256 {
		t.Fatal("private execution identity lost", err)
	}
	execution, err := contract.ParseExecutionInput(private.Content)
	if err != nil || execution.InventoryID != snapshotID || len(execution.Recordings) != 1 || !strings.Contains(string(execution.Recordings[0].Session), "PRIVATE_AUTH") || !strings.Contains(string(execution.Recordings[0].Session), "PRIVATE_QUERY") {
		t.Fatal("private bytes were not captured atomically", err)
	}
	var exchangeID string
	if err := database.DB.Get(&exchangeID, `SELECT id FROM exchanges WHERE recording_id=$1`, recordingID); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Exchanges) != 1 || manifest.Exchanges[0].ID != exchangeID || !manifest.Operations[0].Usable {
		t.Fatal("exchange identity or exact scope lost", manifest)
	}
	if _, err := database.DB.Exec(`UPDATE exchanges SET req_path='/MUTATED_PRIVATE_PATH',req_method='DELETE' WHERE id=$1`, exchangeID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec(`DELETE FROM recordings WHERE id=$1`, recordingID); err != nil {
		t.Fatal(err)
	}
	retained, err := service.GetSnapshot(ctx, taskID, manifest.ExecutionRef)
	if err != nil || string(retained.Content) != string(private.Content) {
		t.Fatal("source changes/deletion changed retained execution inputs", err)
	}
	host, err := recon.New(service)
	if err != nil {
		t.Fatal(err)
	}
	input := roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: snapshotID}}}
	bound, err := host.Tools(ctx, taskID, input)
	if err != nil {
		t.Fatal(err)
	}
	page, err := bound[1].Execute(ctx, rolePipelineJSON(t, map[string]any{"snapshot_id": snapshotID, "offset": 0, "limit": 16}))
	if err != nil || strings.Contains(page.Content, "MUTATED") || !strings.Contains(page.Content, `"method":"GET"`) {
		t.Fatal("reader used mutable or deleted source", page, err)
	}
	data := roles.ReconData{OperationRefs: []string{manifest.Operations[0].ID}, ExchangeRefs: []string{exchangeID}, SetupDependencies: []roles.SetupDependency{}, Coverage: roles.Coverage{UsableOperationRefs: []string{manifest.Operations[0].ID}, MissingInputs: []string{}}}
	result := &contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Selected local inventory inspected", Data: rolePipelineJSON(t, data), Limitations: []string{}, Questions: []string{}}
	if err := host.ValidateResult(ctx, taskID, input, result); err != nil {
		t.Fatal(err)
	}
}

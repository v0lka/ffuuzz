package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
)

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

type executionImportStore struct {
	*reconImportStore
	failInventory bool
}

func (s *executionImportStore) PutSnapshot(ctx context.Context, snapshot contract.Snapshot, epoch string) error {
	if s.failInventory && snapshot.Kind == "input" {
		return contract.ErrLimit
	}
	return s.reconImportStore.PutSnapshot(ctx, snapshot, epoch)
}

func executionImportFixture(t *testing.T) (*autopilot.TaskService, *executionImportStore, *executionImportReader, string, string) {
	t.Helper()
	task, constraints, recording, exchange := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	policyJSON := reconScope(t).CanonicalJSON()
	digest := sha256.Sum256(policyJSON)
	store := &executionImportStore{reconImportStore: &reconImportStore{rolePipelineStore: &rolePipelineStore{view: contract.View{Document: contract.Document{Task: contract.Task{ID: task, State: contract.Planning}}}, snapshots: map[string]contract.Snapshot{constraints: {ID: constraints, TaskID: task, Kind: "constraints", Content: policyJSON, SHA256: hex.EncodeToString(digest[:]), Available: true, ExpiresAt: time.Now().Add(48 * time.Hour)}}}}}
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

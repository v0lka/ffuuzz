package recon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
)

type snapshotFixture struct {
	snapshot contract.Snapshot
	reads    int
}

func (s *snapshotFixture) GetSnapshot(_ context.Context, taskID, snapshotID string) (*contract.Snapshot, error) {
	s.reads++
	if s.snapshot.TaskID != taskID || s.snapshot.ID != snapshotID {
		return nil, contract.ErrNotFound
	}
	copy := s.snapshot
	copy.Content = append([]byte{}, copy.Content...)
	return &copy, nil
}

func fixtureJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func reconFixture(t *testing.T) (*Host, *snapshotFixture, *Manifest, roles.RoleInput, *contract.RoleResult) {
	t.Helper()
	taskID, recordingID, operationA, operationB, exchangeA, exchangeB := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	m := &Manifest{SchemaVersion: 1, TaskID: taskID, ConstraintsRef: uuid.NewString(), Recordings: []Recording{{ID: recordingID, Kind: "scenario", EntryCount: 2, SelectedCount: 2, Complete: true}}, Operations: []Operation{{ID: operationA, Origin: "http://fixture.test:80", Method: "POST", Path: "/[segment]", ExchangeRefs: []string{exchangeA}, Usable: true}, {ID: operationB, Origin: "http://fixture.test:80", Method: "GET", Path: "/[segment]/[segment]", ExchangeRefs: []string{exchangeB}, Usable: true}}, Exchanges: []Exchange{{ID: exchangeA, RecordingID: recordingID, OperationID: operationA, Sequence: 0, Status: 200, InScope: true}, {ID: exchangeB, RecordingID: recordingID, OperationID: operationB, Sequence: 1, Status: 200, InScope: true}}, Gaps: []Gap{}}
	raw := fixtureJSON(t, m)
	if _, err := ParseManifest(raw); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(raw)
	store := &snapshotFixture{snapshot: contract.Snapshot{ID: uuid.NewString(), TaskID: taskID, Kind: "input", Content: raw, SHA256: hex.EncodeToString(digest[:]), Available: true, ExpiresAt: time.Now().Add(time.Hour)}}
	host, err := New(store)
	if err != nil {
		t.Fatal(err)
	}
	input := roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: store.snapshot.ID}}}
	data := roles.ReconData{OperationRefs: []string{operationA, operationB}, ExchangeRefs: []string{exchangeA, exchangeB}, SetupDependencies: []roles.SetupDependency{{OperationRef: operationB, DependsOn: []string{operationA}}}, Coverage: roles.Coverage{UsableOperationRefs: []string{operationB}, MissingInputs: []string{}}}
	result := &contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Selected scenario order inspected", Data: fixtureJSON(t, data), Limitations: []string{}, Questions: []string{}}
	return host, store, m, input, result
}

func replaceManifest(t *testing.T, store *snapshotFixture, m *Manifest) {
	t.Helper()
	store.snapshot.Content = fixtureJSON(t, m)
	digest := sha256.Sum256(store.snapshot.Content)
	store.snapshot.SHA256 = hex.EncodeToString(digest[:])
}

func TestReconReadersAreBoundedImmutableAndSelected(t *testing.T) {
	host, store, m, input, result := reconFixture(t)
	ctx := context.Background()
	bound, err := host.Tools(ctx, m.TaskID, input)
	if err != nil || len(bound) != 2 {
		t.Fatal(bound, err)
	}
	for _, tool := range bound {
		value, err := tool.Execute(ctx, fixtureJSON(t, pageRequest{SnapshotID: store.snapshot.ID, Offset: 0, Limit: 1}))
		if err != nil || len(value.Content) > 32<<10 || !strings.Contains(value.Content, `"redacted":true`) || !strings.Contains(value.Content, `"next_offset":1`) {
			t.Fatal(value, err)
		}
		before := store.reads
		if _, err := tool.Execute(ctx, fixtureJSON(t, pageRequest{SnapshotID: uuid.NewString(), Limit: 1})); !errors.Is(err, contract.ErrPermission) || store.reads != before {
			t.Fatal("foreign snapshot reached storage", err, store.reads, before)
		}
		for _, raw := range []string{`{"snapshot_id":""}`, `{"snapshot_id":"` + store.snapshot.ID + `","offset":0,"offset":1,"limit":1}`, `{"snapshot_id":"` + store.snapshot.ID + `","offset":0,"limit":0}`, `{"snapshot_id":"` + store.snapshot.ID + `","offset":0,"limit":1,"url":"https://foreign.test"}`, `{"snapshot_id":"` + store.snapshot.ID + `","offset":null,"limit":1}`} {
			if _, err := tool.Execute(ctx, []byte(raw)); !errors.Is(err, contract.ErrInvalid) || store.reads != before {
				t.Fatal("invalid tool input reached storage", raw, err)
			}
		}
	}
	if err := host.ValidateResult(ctx, m.TaskID, input, result); err != nil {
		t.Fatal(err)
	}
	store.snapshot.Content = append(store.snapshot.Content, ' ')
	if _, err := bound[0].Execute(ctx, fixtureJSON(t, pageRequest{SnapshotID: store.snapshot.ID, Limit: 1})); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("mutated bytes were accepted", err)
	}
	replaceManifest(t, store, m)
	store.snapshot.ExpiresAt = time.Now().Add(-time.Second)
	if err := host.ValidateResult(ctx, m.TaskID, input, result); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("expired input was accepted", err)
	}
}

func TestReconRejectsInventedReferencesAndInvalidDependencyClaims(t *testing.T) {
	for _, test := range []string{"foreign_operation", "foreign_exchange", "empty_ready", "reverse_order", "self", "duplicate_node", "independent_order", "unclassified", "incomplete"} {
		t.Run(test, func(t *testing.T) {
			host, store, m, input, result := reconFixture(t)
			value, _ := roles.DecodeData("recon", result.Data)
			data := value.(*roles.ReconData)
			switch test {
			case "foreign_operation":
				data.OperationRefs[0] = uuid.NewString()
			case "foreign_exchange":
				data.ExchangeRefs[0] = uuid.NewString()
			case "empty_ready":
				data.Coverage.UsableOperationRefs = []string{}
			case "reverse_order":
				data.SetupDependencies = []roles.SetupDependency{{OperationRef: m.Operations[0].ID, DependsOn: []string{m.Operations[1].ID}}}
			case "self":
				data.SetupDependencies[0].DependsOn[0] = data.SetupDependencies[0].OperationRef
			case "duplicate_node":
				data.SetupDependencies = append(data.SetupDependencies, data.SetupDependencies[0])
			case "independent_order":
				m.Recordings[0].Kind = "independent"
			case "unclassified":
				m.Recordings[0].Kind = "unclassified"
				for i := range m.Operations {
					m.Operations[i].Usable = false
				}
			case "incomplete":
				m.Recordings[0].EntryCount = 3
				m.Recordings[0].Complete = false
				for i := range m.Operations {
					m.Operations[i].Usable = false
				}
			}
			replaceManifest(t, store, m)
			result.Data = fixtureJSON(t, data)
			if err := host.ValidateResult(context.Background(), m.TaskID, input, result); !errors.Is(err, contract.ErrRoleResult) {
				t.Fatal("unsupported result was accepted", test, err)
			}
		})
	}
}

func TestReconIncompleteInputsRequireExplicitGap(t *testing.T) {
	host, store, m, input, result := reconFixture(t)
	m.Recordings[0].EntryCount = 3
	m.Recordings[0].Complete = false
	for i := range m.Operations {
		m.Operations[i].Usable = false
	}
	replaceManifest(t, store, m)
	data := roles.ReconData{OperationRefs: []string{m.Operations[0].ID}, ExchangeRefs: []string{m.Exchanges[0].ID}, SetupDependencies: []roles.SetupDependency{}, Coverage: roles.Coverage{UsableOperationRefs: []string{}, MissingInputs: []string{"Selected scenario inventory is incomplete"}}}
	result.Outcome, result.Limitations, result.Data = "partial", []string{"Inventory is incomplete"}, fixtureJSON(t, data)
	if err := host.ValidateResult(context.Background(), m.TaskID, input, result); err != nil {
		t.Fatal(err)
	}
	data.Coverage.MissingInputs = []string{}
	result.Data = fixtureJSON(t, data)
	if err := host.ValidateResult(context.Background(), m.TaskID, input, result); !errors.Is(err, contract.ErrRoleResult) {
		t.Fatal("silent missing input accepted", err)
	}
}

func TestReconScopeFactsAreNotReinterpretedUnderNewPolicy(t *testing.T) {
	host, _, m, input, _ := reconFixture(t)
	if err := host.CheckScope(context.Background(), m.TaskID, input, m.ConstraintsRef, m.ConstraintsRef); err != nil {
		t.Fatal(err)
	}
	if err := host.CheckScope(context.Background(), m.TaskID, input, m.ConstraintsRef, uuid.NewString()); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("old usable fact accepted under new approval", err)
	}
}

func TestReconLargeEndpointPageShrinksWithoutSkippingFacts(t *testing.T) {
	host, store, m, input, _ := reconFixture(t)
	m.Operations = []Operation{}
	m.Exchanges = []Exchange{}
	m.Recordings[0].EntryCount, m.Recordings[0].SelectedCount = 512, 512
	for i := range 16 {
		op := Operation{ID: uuid.NewString(), Origin: "http://" + strings.Repeat("a", 1900) + ":80", Method: "GET", Path: "/[segment]", ExchangeRefs: []string{}, Usable: true}
		for j := range 32 {
			e := Exchange{ID: uuid.NewString(), RecordingID: m.Recordings[0].ID, OperationID: op.ID, Sequence: i*32 + j, Status: 200, InScope: true}
			op.ExchangeRefs = append(op.ExchangeRefs, e.ID)
			m.Exchanges = append(m.Exchanges, e)
		}
		m.Operations = append(m.Operations, op)
	}
	replaceManifest(t, store, m)
	bound, err := host.Tools(context.Background(), m.TaskID, input)
	if err != nil {
		t.Fatal(err)
	}
	page, err := bound[1].Execute(context.Background(), fixtureJSON(t, pageRequest{SnapshotID: store.snapshot.ID, Limit: 16}))
	if err != nil || len(page.Content) > 32<<10 {
		t.Fatal(err, len(page.Content))
	}
	var result struct {
		Items      []Operation `json:"items"`
		NextOffset *int        `json:"next_offset"`
	}
	if json.Unmarshal([]byte(page.Content), &result) != nil || len(result.Items) == 0 || len(result.Items) >= 16 || result.NextOffset == nil || *result.NextOffset != len(result.Items) {
		t.Fatal("byte-bounded page skipped facts", page.Content)
	}
}

func TestReconManifestRejectsPrivatePathsAndAmbiguousJSON(t *testing.T) {
	_, _, m, _, _ := reconFixture(t)
	raw := string(fixtureJSON(t, m))
	for _, invalid := range []string{strings.Replace(raw, `"schema_version":1`, `"schema_version":1,"schema_version":1`, 1), strings.Replace(raw, `"path":"/[segment]"`, `"path":"/users/PRIVATE"`, 1), strings.Replace(raw, `"gaps":[]`, `"gaps":null`, 1), strings.Replace(raw, `"gaps":[]`, `"gaps":[],"headers":{"Authorization":"PRIVATE"}`, 1)} {
		if _, err := ParseManifest([]byte(invalid)); !errors.Is(err, contract.ErrInvalid) {
			t.Fatal("ambiguous/private manifest accepted", err)
		}
	}
}

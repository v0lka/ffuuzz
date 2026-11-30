package engine

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

const frozenCampaignID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
const frozenRecordingID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

func frozenInputFixture(t *testing.T, origin string) (model.Campaign, model.FrozenCampaignInput, model.RecordingSession) {
	t.Helper()
	campaign := model.Campaign{ID: frozenCampaignID, Status: model.CampaignCreated, RecordingIDs: []string{}, Config: model.CampaignConfig{
		Target: model.TargetURL{BaseURL: origin}, Limits: model.CampaignLimits{Workers: 1, MaxTests: 3, RPS: 10000, ReqTimeoutMs: 1000, SequenceShare: 0},
		Mutations: model.MutationConfig{JSONBody: true, JSON: []string{"boundary_values"}, Intensity: 1},
	}}
	session := model.RecordingSession{ID: frozenRecordingID, Kind: model.RecordingScenario, EntryCount: 2, Entries: []model.Exchange{
		{RequestID: "same-captured-id", Request: model.RequestData{Method: "POST", Path: "/items/1", Headers: http.Header{"Content-Type": {"application/json"}, "X-Phase": {"setup"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"name":"setup","id":123}`))}, Response: model.ResponseData{Status: 204}},
		{RequestID: "same-captured-id", Request: model.RequestData{Method: "POST", Path: "/items/2", Headers: http.Header{"Content-Type": {"application/json"}, "X-Phase": {"target"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"name":"target","id":9007199254740993}`))}, Response: model.ResponseData{Status: 204}},
	}}
	raw, err := json.Marshal(campaign.Config)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(raw)
	// A separate byte copy stands for a verified durable snapshot, never the
	// live session value that the test mutates after acceptance.
	saved, err := json.Marshal(session)
	if err != nil {
		t.Fatal(err)
	}
	input := model.FrozenCampaignInput{CampaignID: campaign.ID, ConfigSHA256: hex.EncodeToString(digest[:]), RecordingIDs: []string{frozenRecordingID}, Targets: []model.FrozenMutationTarget{{RecordingID: frozenRecordingID, ExchangeIndex: 1}}, Read: func(ctx context.Context, emit func(model.RecordingSession) error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		var owned model.RecordingSession
		if err := json.Unmarshal(saved, &owned); err != nil {
			return err
		}
		return emit(owned)
	}}
	return campaign, input, session
}

type forbiddenFrozenLoader struct{ calls atomic.Int32 }

func (s *forbiddenFrozenLoader) OpenSource(context.Context, []string, func(model.RecordingSession) error) (corpus.Source, error) {
	s.calls.Add(1)
	return nil, errors.New("mutable recordings must not be loaded")
}

func waitFrozenRun(t *testing.T, e *Engine) {
	t.Helper()
	done := make(chan struct{})
	go func() { e.campaignWG.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("frozen campaign did not drain")
	}
}

func TestFrozenCampaignOnlyMutatesExactTargetAndKeepsSelectedBytes(t *testing.T) {
	type sentRequest struct{ phase, path, body string }
	var mu sync.Mutex
	var sent []sentRequest
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		mu.Lock()
		sent = append(sent, sentRequest{req.Header.Get("X-Phase"), req.URL.Path, string(body)})
		mu.Unlock()
		w.WriteHeader(204)
	}))
	defer target.Close()
	campaign, input, live := frozenInputFixture(t, target.URL)
	live.Entries[0].Request.Path = "/unselected-later-edit"
	live.Entries[1].Request.BodyB64 = base64.StdEncoding.EncodeToString([]byte(`{"later":true}`))
	store := &runHistoryFixture{mockCampaignStore: &mockCampaignStore{}, campaign: campaign}
	loader := &forbiddenFrozenLoader{}
	e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, loader, t.TempDir(), zerolog.Nop())
	defer func() { _ = e.StopAll(context.Background()) }()
	if err := e.StartCampaign(model.WithFrozenCampaignInput(context.Background(), input), &campaign); err != nil {
		t.Fatal(err)
	}
	waitFrozenRun(t, e)
	mu.Lock()
	defer mu.Unlock()
	if loader.calls.Load() != 0 || len(sent) != 6 {
		t.Fatal("incorrect corpus or request count", loader.calls.Load(), sent)
	}
	for i := 0; i < len(sent); i += 2 {
		if sent[i] != (sentRequest{"setup", "/items/1", `{"name":"setup","id":123}`}) || sent[i+1].phase != "target" || sent[i+1].path != "/items/2" || sent[i+1].body == `{"name":"target","id":9007199254740993}` || sent[i+1].body == `{"later":true}` {
			t.Fatal("mutation escaped exact target or used mutable inputs", sent)
		}
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.history) != 1 || store.history[0].AlgorithmVersion != model.FrozenCampaignRunAlgorithmVersion || store.history[0].CorpusSHA256 == "" || store.history[0].Status != model.CampaignFinished {
		t.Fatal("controlled run identity or completion lost", store.history)
	}
}

func TestFrozenSourceFailureNeverFallsBackToRecordings(t *testing.T) {
	for _, failure := range []error{model.ErrRunInputsUnavailable, corpus.ErrSnapshotCorrupt} {
		t.Run(failure.Error(), func(t *testing.T) {
			campaign, input, _ := frozenInputFixture(t, "http://127.0.0.1:1")
			input.Read = func(context.Context, func(model.RecordingSession) error) error { return failure }
			store := &runHistoryFixture{mockCampaignStore: &mockCampaignStore{}, campaign: campaign}
			loader := &forbiddenFrozenLoader{}
			e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, loader, t.TempDir(), zerolog.Nop())
			defer func() { _ = e.StopAll(context.Background()) }()
			if err := e.StartCampaign(model.WithFrozenCampaignInput(context.Background(), input), &campaign); !errors.Is(err, failure) {
				t.Fatal(err)
			}
			if loader.calls.Load() != 0 || e.IsRunning(campaign.ID) || e.resources.workers != 0 || len(store.history) != 1 || store.history[0].Status != model.CampaignFailed || store.history[0].Execution.RequestsAttempted != 0 {
				t.Fatal("failed source fell back, leaked workers or sent traffic", loader.calls.Load(), store.history)
			}
		})
	}
}

func TestFrozenIndependentRecordingSendsOnlySelectedTarget(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		paths = append(paths, req.URL.Path)
		mu.Unlock()
		w.WriteHeader(204)
	}))
	defer target.Close()
	campaign, input, session := frozenInputFixture(t, target.URL)
	session.Kind = model.RecordingIndependent
	session.Entries = append(session.Entries, model.Exchange{RequestID: "same-captured-id", Request: model.RequestData{Method: "GET", Path: "/must-not-send"}})
	session.EntryCount = len(session.Entries)
	input.Read = func(_ context.Context, emit func(model.RecordingSession) error) error { return emit(session) }
	store := &runHistoryFixture{mockCampaignStore: &mockCampaignStore{}, campaign: campaign}
	loader := &forbiddenFrozenLoader{}
	e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, loader, t.TempDir(), zerolog.Nop())
	defer func() { _ = e.StopAll(context.Background()) }()
	if err := e.StartCampaign(model.WithFrozenCampaignInput(context.Background(), input), &campaign); err != nil {
		t.Fatal(err)
	}
	waitFrozenRun(t, e)
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(paths, []string{"/items/2", "/items/2", "/items/2"}) || loader.calls.Load() != 0 {
		t.Fatal("independent recording replayed unselected neighbors", paths)
	}
}

func TestFrozenIndependentTargetsRemapOriginalPositionsToSingleEntryCases(t *testing.T) {
	_, input, session := frozenInputFixture(t, "http://127.0.0.1:1")
	session.Kind = model.RecordingIndependent
	input.Targets = append(input.Targets, model.FrozenMutationTarget{RecordingID: session.ID, ExchangeIndex: 0})
	input.Read = func(_ context.Context, emit func(model.RecordingSession) error) error { return emit(session) }
	e := NewEngine(nil, nil, nil, nil, "", zerolog.Nop())
	source, targets, err := e.frozenCampaignSource(context.Background(), input, func(model.RecordingSession) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.Close() }()
	if !reflect.DeepEqual(targets, []ExchangeRef{{SessionIdx: 1, ExchangeIdx: 0}, {SessionIdx: 0, ExchangeIdx: 0}}) || len(source.Index()) != 2 {
		t.Fatal("original positions were lost while splitting independent inputs", targets, source.Index())
	}
	for i, path := range []string{"/items/1", "/items/2"} {
		seed, release, err := source.Borrow(context.Background(), i)
		if err != nil {
			t.Fatal(err)
		}
		if seed.ID != session.ID || seed.Kind != model.RecordingIndependent || len(seed.Entries) != 1 || seed.Entries[0].Request.Path != path {
			t.Fatal("independent case lost original provenance or retained neighbors", seed)
		}
		release()
	}
}

func TestFrozenInputMismatchRejectedBeforeAdmission(t *testing.T) {
	for _, name := range []string{"config", "recording", "target", "duplicate_target", "sequence", "missing_provenance"} {
		t.Run(name, func(t *testing.T) {
			campaign, input, _ := frozenInputFixture(t, "http://127.0.0.1:1")
			switch name {
			case "config":
				campaign.Config.Limits.MaxTests++
			case "recording":
				campaign.RecordingIDs = []string{"cccccccc-cccc-4ccc-8ccc-cccccccccccc"}
			case "target":
				input.Targets[0].RecordingID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
			case "duplicate_target":
				input.Targets = append(input.Targets, input.Targets[0])
			case "sequence":
				campaign.Config.Mutations.Sequence = true
			case "missing_provenance":
				input.SnapshotID = frozenRecordingID
			}
			store := &runHistoryFixture{mockCampaignStore: &mockCampaignStore{}, campaign: campaign}
			e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
			defer func() { _ = e.StopAll(context.Background()) }()
			if err := e.StartCampaign(model.WithFrozenCampaignInput(context.Background(), input), &campaign); !errors.Is(err, model.ErrInvalidFrozenCampaignInput) {
				t.Fatal(err)
			}
			if len(store.history) != 0 || e.resources.workers != 0 || e.IsRunning(campaign.ID) {
				t.Fatal("invalid binding consumed admission", store.history)
			}
		})
	}
}

func TestStopCancelsFrozenInputPreparation(t *testing.T) {
	campaign, input, _ := frozenInputFixture(t, "http://127.0.0.1:1")
	entered := make(chan struct{})
	input.Read = func(ctx context.Context, _ func(model.RecordingSession) error) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	}
	store := &runHistoryFixture{mockCampaignStore: &mockCampaignStore{}, campaign: campaign}
	e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
	defer func() { _ = e.StopAll(context.Background()) }()
	finished := make(chan error, 1)
	go func() {
		finished <- e.StartCampaign(model.WithFrozenCampaignInput(context.Background(), input), &campaign)
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("preparation did not start")
	}
	if err := e.StopCampaign(context.Background(), campaign.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Stop did not interrupt frozen preparation")
	}
	if e.resources.workers != 0 || e.IsRunning(campaign.ID) || len(store.history) != 1 || store.history[0].Status != model.CampaignStopped || store.history[0].Execution.RequestsAttempted != 0 {
		t.Fatal("stopped preparation leaked or appeared successful", store.history)
	}
}

func TestFrozenPlannerSeparatesSetupSharingTargetEndpoint(t *testing.T) {
	_, _, session := frozenInputFixture(t, "http://127.0.0.1:1")
	planner, err := NewTargetedEndpointPlanner([]model.RecordingSession{session}, nil, 1, 42, []ExchangeRef{{SessionIdx: 0, ExchangeIdx: 1}})
	if err != nil {
		t.Fatal(err)
	}
	for range 100 {
		_, ref := planner.Pick()
		if ref != (ExchangeRef{SessionIdx: 0, ExchangeIdx: 1}) {
			t.Fatal("setup exchange entered mutation selection", ref)
		}
	}
	if got := planner.Snapshot(); len(got) != 1 || got[0].Tests != 100 {
		t.Fatal(got)
	}
	for _, targets := range [][]ExchangeRef{nil, {{SessionIdx: 0, ExchangeIdx: 2}}, {{SessionIdx: 0, ExchangeIdx: 1}, {SessionIdx: 0, ExchangeIdx: 1}}} {
		if _, err := NewTargetedEndpointPlanner([]model.RecordingSession{session}, nil, 0, 42, targets); !errors.Is(err, model.ErrInvalidFrozenCampaignInput) {
			t.Fatal("invalid target mask accepted", targets, err)
		}
	}
}

func TestControlledHistoricalRepeatCannotDiscardTargetMask(t *testing.T) {
	inputs := &model.CampaignRunInputs{Version: model.CampaignRunInputVersion, Run: model.CampaignRun{ConfigVersion: model.CampaignRunConfigVersion, AlgorithmVersion: model.FrozenCampaignRunAlgorithmVersion}}
	e := NewEngine(nil, nil, nil, nil, "", zerolog.Nop(), WithRunInputs(rejectedRunInputs{inputs: inputs}, model.DefaultStorageLimits()))
	if err := e.RepeatCampaignRun(context.Background(), &model.Campaign{ID: frozenCampaignID}, "run"); !errors.Is(err, model.ErrIncompatibleRun) {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(e.running, map[string]*campaignRuntime{}) || e.resources.workers != 0 {
		t.Fatal("incompatible repetition consumed admission")
	}
}

package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"ffuuzz/internal/triage"
)

type triageFixtureFindings struct {
	campaign, run string
	refs          []string
	calls         atomic.Int32
}

func (f *triageFixtureFindings) RunFindingRefs(_ context.Context, campaign, run string, limit, offset int) ([]string, error) {
	f.calls.Add(1)
	if campaign != f.campaign || run != f.run || limit != 65 || offset != 0 {
		return nil, contract.ErrPermission
	}
	return append([]string{}, f.refs...), nil
}

type triageFixtureEvidence struct {
	sources map[string]*operations.FindingEvidenceSource
	calls   atomic.Int32
	read    func(context.Context, string) (*operations.FindingEvidenceSource, error)
}

func (r *triageFixtureEvidence) CaptureFindingEvidence(ctx context.Context, id string, limit int64) (*operations.FindingEvidenceSource, error) {
	r.calls.Add(1)
	if limit != 4<<20 {
		return nil, contract.ErrInvalid
	}
	if r.read != nil {
		return r.read(ctx, id)
	}
	if value := r.sources[id]; value != nil {
		return value, nil
	}
	return nil, operations.Fail("NOT_FOUND", "finding missing", operations.KindNotFound)
}

func triageProjectionFixture(t *testing.T) (*autopilot.TaskService, *executionImportStore, autopilot.RoleBinding, *triageFixtureFindings, *triageFixtureEvidence, string) {
	t.Helper()
	service, store, _, task, constraints := executionImportFixture(t)
	sourceID, fuzzerStep, triageStep := uuid.NewString(), uuid.NewString(), uuid.NewString()
	campaign, run, startOperation, action := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	findingID, artifactID, historicalRun := uuid.NewString(), uuid.NewString(), uuid.NewString()
	fuzzerInput := roles.Input{SchemaVersion: 1, TaskID: task, StepID: fuzzerStep, RoleID: "fuzzer", PlanVersion: 1, Objective: "Source checks", ConstraintsRef: constraints, Input: roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: uuid.NewString()}}, CompletionCondition: "run_terminal"}}
	inputRaw := rolePipelineJSON(t, fuzzerInput)
	data := roles.FuzzerData{OperationRefs: []string{startOperation}, CampaignRefs: []string{campaign}, RunRefs: []string{run}, StatisticsRefs: []string{run}, FindingRefs: []string{findingID}, CompletionCondition: "run_terminal"}
	store.view.Document.Task.State, store.view.Document.Task.StartedAt = contract.Running, time.Now().Add(-time.Minute)
	store.view.Document.Steps = map[string]contract.Step{fuzzerStep: {ID: fuzzerStep, Role: "fuzzer"}, triageStep: {ID: triageStep, Role: "triage"}}
	store.view.Document.Delegations = map[string]contract.Delegation{sourceID: {ID: sourceID, StepID: fuzzerStep, PlanVersion: 1, Status: "completed", Execution: &contract.DelegationExecution{RoleID: "fuzzer", Input: inputRaw, InputSHA256: fuzzerSHA(inputRaw)}, Result: &contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Source run finished", Data: rolePipelineJSON(t, data), Limitations: []string{}, Questions: []string{}}}}
	store.view.Document.FuzzerSteps = map[string]contract.FuzzerStep{fuzzerStep: {StepID: fuzzerStep, CampaignID: campaign, RunID: run, StartOperationID: startOperation, RunStatus: "FINISHED", ObservedStarted: true}}
	store.view.Document.Actions = map[string]contract.Action{action: {ID: action, StepID: fuzzerStep, Kind: "campaign_start", RequestKey: uuid.NewString(), Status: "completed"}}
	store.view.Document.Resources = map[string]contract.Resource{run: {ID: run, ActionID: action, Kind: "run", ResourceID: campaign, RunID: run, Status: "terminal"}, startOperation: {ID: startOperation, ActionID: action, Kind: "operation", ResourceID: startOperation, Status: "terminal"}}
	binding := autopilot.RoleBinding{TaskID: task, StepID: triageStep, RoleID: "triage", PlanVersion: 1, Input: roles.Input{SchemaVersion: 1, TaskID: task, StepID: triageStep, RoleID: "triage", PlanVersion: 1, Objective: "Review source evidence", ConstraintsRef: constraints, Input: roles.RoleInput{Sources: []roles.Source{{Kind: "step_result", ID: sourceID}}}}}
	f := model.Finding{ID: findingID, CampaignID: campaign, RunID: historicalRun, ArtifactID: artifactID, Type: model.FindingServerError, Status: model.FindingConfirmed, Severity: model.SeverityMedium, Endpoint: "/PRIVATE_ENDPOINT", MutationPayload: "PRIVATE_MUTATION", ReproduceStatus: "CONFIRMED", ReproduceResult: &model.ReproductionResult{Verdict: "confirmed"}}
	p := model.ArtifactPayload{SchemaVersion: 2, FindingID: findingID, CampaignID: campaign, RunID: historicalRun, MatchedExchangeIndex: new(int), Target: model.TargetURL{BaseURL: "https://PRIVATE_HOST"}, Session: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "POST", Path: "/PRIVATE_PATH", Query: "token=PRIVATE_QUERY", Headers: map[string][]string{"Authorization": {"PRIVATE_AUTH"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"private":"PRIVATE_REQUEST_BODY"}`))}, Response: model.ResponseData{Status: 500, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"message":"PRIVATE_RESPONSE_BODY"}`))}}}}}
	raw := rolePipelineJSON(t, p)
	source := &operations.FindingEvidenceSource{Finding: f, Artifact: &model.Artifact{ID: artifactID, FindingID: findingID, State: "READY", SHA256: fuzzerSHA(raw), SizeBytes: int64(len(raw)), FilePath: "PRIVATE_DIRECTORY/evidence.json"}, ArtifactSizeBytes: int64(len(raw)), ArtifactRunID: historicalRun, Evidence: triage.BuildFindingEvidence(&f, &p), State: "ready"}
	return service, store, binding, &triageFixtureFindings{campaign: campaign, run: run, refs: []string{findingID}}, &triageFixtureEvidence{sources: map[string]*operations.FindingEvidenceSource{findingID: source}}, findingID
}

func TestTriageProjectionFreezesExactOccurrencesSafeEvidenceAndHistoricalProvenance(t *testing.T) {
	service, store, binding, findings, evidence, finding := triageProjectionFixture(t)
	ports, err := triageProjectionPorts(service, findings, evidence)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	info, err := ports.Input(ctx, binding)
	if err != nil || !reflect.DeepEqual(info.FindingRefs, []string{finding}) || !reflect.DeepEqual(info.RunRefs, []string{findings.run}) || info.Truncated {
		t.Fatal(info, err)
	}
	detail, err := ports.Detail(ctx, binding, finding)
	if err != nil || detail.HistoricalStatus != "CONFIRMED" || detail.HistoricalReproduceVerdict != "confirmed" {
		t.Fatal(detail, err)
	}
	proof, err := ports.Evidence(ctx, binding, finding)
	if err != nil || proof.State != "ready" || proof.ArtifactSizeBytes != evidence.sources[finding].ArtifactSizeBytes || proof.ArtifactSizeBytes <= 0 || proof.ArtifactRunRef != evidence.sources[finding].Finding.RunID || proof.ArtifactRunRef == findings.run || !reflect.DeepEqual(proof.RunRefs, []string{findings.run}) || !canonicalReconID(proof.EvidenceRef) {
		t.Fatal(proof, err)
	}
	before := rolePipelineJSON(t, proof)
	for _, raw := range [][]byte{rolePipelineJSON(t, detail), before} {
		if strings.Contains(string(raw), "PRIVATE") || strings.Contains(string(raw), "https://") || strings.Contains(string(raw), "file_path") {
			t.Fatal("private input escaped", string(raw))
		}
	}
	for _, snapshot := range store.snapshots {
		if snapshot.Kind == "triage_evidence" && (strings.Contains(string(snapshot.Content), "PRIVATE") || snapshot.ExpiresAt.After(time.Now().Add(24*time.Hour))) {
			t.Fatal("snapshot leaked bytes or retained too long")
		}
	}
	// Later SQL updates/deletions and changed artifact content cannot substitute
	// for the first captured source, including finding status and memberships.
	evidence.sources[finding].ArtifactSizeBytes++
	evidence.sources[finding].Artifact.SizeBytes++
	replaced, err := ports.Evidence(context.Background(), binding, finding)
	if err != nil || string(rolePipelineJSON(t, replaced)) != string(before) {
		t.Fatal("replacement changed frozen artifact size", err)
	}
	findings.refs, evidence.sources = nil, nil
	after, err := ports.Evidence(ctx, binding, finding)
	if err != nil || string(rolePipelineJSON(t, after)) != string(before) || findings.calls.Load() != 1 || evidence.calls.Load() != 1 {
		t.Fatal("mutable source reread", err, findings.calls.Load(), evidence.calls.Load())
	}
	if _, err := ports.Detail(ctx, binding, uuid.NewString()); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("foreign finding returned", err)
	}
	if _, err := ports.Evidence(ctx, binding, uuid.NewString()); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("foreign evidence returned", err)
	}
}

func TestTriageProjectionRejectsUnselectedOrUnownedSourceRuns(t *testing.T) {
	for _, scenario := range []string{"snapshot", "foreign_source", "wrong_role", "input_digest", "input_task", "state_run", "run_resource", "wrong_action", "preparation_resource"} {
		t.Run(scenario, func(t *testing.T) {
			service, store, binding, findings, evidence, _ := triageProjectionFixture(t)
			sourceID := binding.Input.Input.Sources[0].ID
			d := store.view.Document.Delegations[sourceID]
			switch scenario {
			case "snapshot":
				binding.Input.Input.Sources[0].Kind = "snapshot"
			case "foreign_source":
				binding.Input.Input.Sources[0].ID = uuid.NewString()
			case "wrong_role":
				d.Execution.RoleID = "recon"
			case "input_digest":
				d.Execution.InputSHA256 = strings.Repeat("f", 64)
			case "input_task":
				var parsed roles.Input
				_ = json.Unmarshal(d.Execution.Input, &parsed)
				parsed.TaskID = uuid.NewString()
				d.Execution.Input = rolePipelineJSON(t, parsed)
				d.Execution.InputSHA256 = fuzzerSHA(d.Execution.Input)
			case "state_run":
				state := store.view.Document.FuzzerSteps[d.StepID]
				state.RunID = uuid.NewString()
				store.view.Document.FuzzerSteps[d.StepID] = state
			case "run_resource":
				delete(store.view.Document.Resources, findings.run)
			case "wrong_action":
				for id, action := range store.view.Document.Actions {
					action.StepID = binding.StepID
					store.view.Document.Actions[id] = action
				}
			case "preparation_resource":
				for id, resource := range store.view.Document.Resources {
					if resource.Kind == "operation" {
						delete(store.view.Document.Resources, id)
					}
				}
			}
			store.view.Document.Delegations[sourceID] = d
			ports, err := triageProjectionPorts(service, findings, evidence)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ports.Input(context.Background(), binding); !errors.Is(err, contract.ErrPermission) {
				t.Fatal("unowned source accepted", err)
			}
			if findings.calls.Load() != 0 || evidence.calls.Load() != 0 {
				t.Fatal("unowned input reached readers")
			}
		})
	}
}

func TestTriageProjectionExpiredMissingOrCorruptSnapshotNeverRecaptures(t *testing.T) {
	for _, scenario := range []string{"expired", "unavailable", "wrong_kind", "changed_bytes"} {
		t.Run(scenario, func(t *testing.T) {
			service, store, binding, findings, evidence, finding := triageProjectionFixture(t)
			ports, _ := triageProjectionPorts(service, findings, evidence)
			if _, err := ports.Input(context.Background(), binding); err != nil {
				t.Fatal(err)
			}
			for id, snapshot := range store.snapshots {
				if snapshot.Kind != "triage_evidence" {
					continue
				}
				switch scenario {
				case "expired":
					snapshot.ExpiresAt = time.Now().Add(-time.Second)
				case "unavailable":
					snapshot.Available = false
				case "wrong_kind":
					snapshot.Kind = "input"
				case "changed_bytes":
					snapshot.Content = append(snapshot.Content, ' ')
				}
				store.snapshots[id] = snapshot
			}
			if _, err := ports.Evidence(context.Background(), binding, finding); err == nil {
				t.Fatal("invalid retained evidence returned")
			}
			if findings.calls.Load() != 1 || evidence.calls.Load() != 1 {
				t.Fatal("invalid snapshot recaptured mutable inputs")
			}
		})
	}
}

func TestTriageProjectionZeroFindingsIncompleteSourceAndExplicitUnavailableEvidence(t *testing.T) {
	for _, scenario := range []string{"zero", "growing_run", "deleted_finding", "oversized_projection", "unknown_metadata"} {
		t.Run(scenario, func(t *testing.T) {
			service, store, binding, findings, evidence, finding := triageProjectionFixture(t)
			switch scenario {
			case "zero":
				findings.refs = []string{}
			case "growing_run":
				for id, state := range store.view.Document.FuzzerSteps {
					state.ObservationPending = true
					store.view.Document.FuzzerSteps[id] = state
				}
			case "deleted_finding":
				evidence.sources = nil
			case "oversized_projection":
				source := evidence.sources[finding]
				for range 60 {
					source.Evidence.Samples = append(source.Evidence.Samples, model.EvidenceSample{Source: "finding.details", Body: model.EvidenceBody{JSONShape: strings.Repeat("{}", 4096)}})
				}
			case "unknown_metadata":
				source := evidence.sources[finding]
				source.Finding.Type, source.Finding.Status, source.Finding.Severity = "PRIVATE_TYPE", "PRIVATE_STATUS", "PRIVATE_SEVERITY"
				source.Finding.ReproduceStatus, source.Finding.ReproduceResult.Verdict = "PRIVATE_STATUS", "PRIVATE_VERDICT"
			}
			ports, _ := triageProjectionPorts(service, findings, evidence)
			info, err := ports.Input(context.Background(), binding)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "zero" {
				if info.FindingRefs == nil || len(info.FindingRefs) != 0 || evidence.calls.Load() != 0 {
					t.Fatal(info)
				}
				return
			}
			if scenario == "growing_run" && !info.Truncated {
				t.Fatal("active source presented complete")
			}
			proof, err := ports.Evidence(context.Background(), binding, finding)
			if err != nil || len(proof.Payload) > 24<<10 {
				t.Fatal(proof, err)
			}
			if (scenario == "deleted_finding" || scenario == "oversized_projection") && proof.State == "ready" {
				t.Fatal("incomplete proof ready")
			}
			detail, err := ports.Detail(context.Background(), binding, finding)
			if err != nil || strings.Contains(string(rolePipelineJSON(t, detail)), "PRIVATE") {
				t.Fatal(detail, err)
			}
		})
	}
}

func TestTriageProjectionCapsFindingManifestAndObservesConcurrentFirstPublication(t *testing.T) {
	service, store, binding, findings, evidence, finding := triageProjectionFixture(t)
	for range 64 {
		findings.refs = append(findings.refs, uuid.NewString())
	}
	ports, _ := triageProjectionPorts(service, findings, evidence)
	info, err := ports.Input(context.Background(), binding)
	if err != nil || len(info.FindingRefs) != 64 || !info.Truncated || evidence.calls.Load() != 64 {
		t.Fatal(info, err)
	}
	// A separate binding races two accepted read projections. Every observer
	// receives the stored winner rather than an uncommitted second capture.
	store.snapshots = map[string]contract.Snapshot{}
	findings.refs = []string{finding}
	entered, release := make(chan struct{}, 2), make(chan struct{})
	evidence.read = func(context.Context, string) (*operations.FindingEvidenceSource, error) {
		entered <- struct{}{}
		<-release
		return evidence.sources[finding], nil
	}
	var wg sync.WaitGroup
	proofs := make([]autopilot.TriageFindingEvidence, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); proofs[i], errs[i] = ports.Evidence(context.Background(), binding, finding) }()
	}
	for range 2 {
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("capture not entered")
		}
	}
	close(release)
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || !reflect.DeepEqual(proofs[0], proofs[1]) || len(store.snapshots) != 1 {
		t.Fatal("concurrent evidence diverged", errs)
	}
}

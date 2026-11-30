package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
	"github.com/v0lka/sp4rk/tools"
)

func TestTriageAttemptSourceRequiresFirstPublishedEvidence(t *testing.T) {
	service, store, binding, findings, reader, finding := triageProjectionFixture(t)
	ports, err := triageProjectionPorts(service, findings, reader)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := ports.Source(ctx, binding, finding, findings.run); !errors.Is(err, contract.ErrExecutionInputsUnavailable) || findings.calls.Load() != 0 || reader.calls.Load() != 0 {
		t.Fatal("source admission captured new evidence", err, findings.calls.Load(), reader.calls.Load())
	}
	if _, err := ports.Input(ctx, binding); err != nil {
		t.Fatal(err)
	}
	source, err := ports.Source(ctx, binding, finding, findings.run)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := ports.Evidence(ctx, binding, finding)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, ok := store.snapshots[source.SnapshotID]
	if !ok || snapshot.Kind != "triage_evidence" || source.SnapshotSHA256 != snapshot.SHA256 || source.EvidenceID != proof.EvidenceRef || source.FindingID != finding || source.CampaignID != findings.campaign || source.OccurrenceRunID != findings.run || source.ArtifactID != proof.ArtifactRef || source.ArtifactRunID != proof.ArtifactRunRef || source.ArtifactRunID == source.OccurrenceRunID || source.ArtifactSHA256 != proof.ArtifactSHA256 || source.ArtifactSizeBytes != proof.ArtifactSizeBytes {
		t.Fatal("source lost immutable identity or historical provenance", source)
	}
	reader.sources, findings.refs = nil, nil
	again, err := ports.Source(ctx, binding, finding, findings.run)
	if err != nil || source != again || findings.calls.Load() != 1 || reader.calls.Load() != 1 {
		t.Fatal("source reopened mutable readers", again, err)
	}
	for _, selection := range [][2]string{{uuid.NewString(), findings.run}, {finding, uuid.NewString()}} {
		if _, err := ports.Source(ctx, binding, selection[0], selection[1]); !errors.Is(err, contract.ErrPermission) {
			t.Fatal("unselected source accepted", selection, err)
		}
	}
	snapshot.Available = false
	store.snapshots[source.SnapshotID] = snapshot
	if _, err := ports.Source(ctx, binding, finding, findings.run); !errors.Is(err, contract.ErrExecutionInputsUnavailable) || findings.calls.Load() != 1 || reader.calls.Load() != 1 {
		t.Fatal("unavailable snapshot triggered substitution", err)
	}
}

func TestTriageAttemptSourceRejectsIncompletePinnedMetadata(t *testing.T) {
	for _, mode := range []string{"unknown_size", "missing_original_run", "unavailable", "not_ready", "invalid_digest", "unselected_occurrence"} {
		t.Run(mode, func(t *testing.T) {
			service, store, binding, findings, reader, finding := triageProjectionFixture(t)
			ports, err := triageProjectionPorts(service, findings, reader)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ports.Input(context.Background(), binding); err != nil {
				t.Fatal(err)
			}
			// An adversarial stored snapshot still has a valid envelope digest;
			// active admission must validate the pinned facts themselves.
			for id, snapshot := range store.snapshots {
				if snapshot.Kind != "triage_evidence" {
					continue
				}
				var bundle triageEvidenceBundle
				if err := json.Unmarshal(snapshot.Content, &bundle); err != nil {
					t.Fatal(err)
				}
				switch mode {
				case "unknown_size":
					bundle.Evidence[0].ArtifactSizeBytes = 0
				case "missing_original_run":
					bundle.Evidence[0].ArtifactRunRef = ""
				case "unavailable":
					bundle.Evidence[0].State = "unavailable"
				case "not_ready":
					bundle.Evidence[0].ArtifactState = "PENDING"
				case "invalid_digest":
					bundle.Evidence[0].ArtifactSHA256 = strings.Repeat("Z", 64)
				case "unselected_occurrence":
					bundle.Evidence[0].RunRefs = []string{uuid.NewString()}
				}
				snapshot.Content = rolePipelineJSON(t, bundle)
				snapshot.SHA256 = fuzzerSHA(snapshot.Content)
				store.snapshots[id] = snapshot
			}
			if _, err := ports.Source(context.Background(), binding, finding, findings.run); err == nil {
				t.Fatal("incomplete or inconsistent source accepted")
			}
			if findings.calls.Load() != 1 || reader.calls.Load() != 1 {
				t.Fatal("admission reread mutable sources")
			}
		})
	}
}

type triageAttemptToolObservation struct {
	AttemptRef      string                 `json:"attempt_ref"`
	FindingRef      string                 `json:"finding_ref"`
	EvidenceRef     string                 `json:"evidence_ref"`
	RunRef          string                 `json:"run_ref"`
	State           contract.AttemptState  `json:"state"`
	CancelRequested bool                   `json:"cancel_requested"`
	Result          contract.AttemptResult `json:"result"`
}

func triageAttemptE2ETools(t *testing.T, f *attemptE2EFixture) (autopilot.RoleBinding, map[string]tools.Tool) {
	t.Helper()
	ctx := context.Background()
	view, err := f.service.Get(ctx, f.task)
	if err != nil {
		t.Fatal(err)
	}
	d := view.Document.Delegations[f.base.delegate]
	input, err := roles.ParseInput("triage", d.Execution.Input)
	if err != nil {
		t.Fatal(err)
	}
	binding := autopilot.RoleBinding{TaskID: f.task, DelegationID: d.ID, StepID: d.StepID, PlanVersion: d.PlanVersion, RoleID: "triage", Input: *input}
	snapshot, err := f.service.GetSnapshot(ctx, f.task, f.source.SnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	var bundle triageEvidenceBundle
	if err := json.Unmarshal(snapshot.Content, &bundle); err != nil {
		t.Fatal(err)
	}
	ports := autopilot.TriagePorts{
		Input: func(context.Context, autopilot.RoleBinding) (autopilot.TriageInputInfo, error) {
			return bundle.Input, nil
		},
		Detail: func(_ context.Context, _ autopilot.RoleBinding, finding string) (autopilot.TriageFindingDetail, error) {
			if finding != f.source.FindingID {
				return autopilot.TriageFindingDetail{}, contract.ErrPermission
			}
			return autopilot.TriageFindingDetail{FindingRef: finding, RunRefs: []string{f.source.OccurrenceRunID}, Type: "SERVER_ERROR", HistoricalStatus: "UNCONFIRMED", Severity: "unknown"}, nil
		},
		Evidence: func(_ context.Context, _ autopilot.RoleBinding, finding string) (autopilot.TriageFindingEvidence, error) {
			if finding != f.source.FindingID {
				return autopilot.TriageFindingEvidence{}, contract.ErrPermission
			}
			return bundle.Evidence[0], nil
		},
		Source: func(_ context.Context, _ autopilot.RoleBinding, finding, run string) (contract.AttemptSource, error) {
			if finding != f.source.FindingID || run != f.source.OccurrenceRunID {
				return contract.AttemptSource{}, contract.ErrPermission
			}
			return f.source, nil
		},
	}
	preparer, err := newAttemptArtifactPreparer(f.service, f.ops.FindingService)
	if err != nil {
		t.Fatal(err)
	}
	executor, err := newPreparedAttemptExecutor(f.service, f.ops.FindingService)
	if err != nil {
		t.Fatal(err)
	}
	attempts, err := autopilotAttemptHost(f.service, preparer, executor)
	if err != nil {
		t.Fatal(err)
	}
	host, err := autopilot.NewActiveTriageHost(f.service, ports, attempts)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := host.Tools(ctx, binding)
	if err != nil || len(bound) != 7 {
		t.Fatal("active tools not installed", len(bound), err)
	}
	indexed := map[string]tools.Tool{}
	for _, tool := range bound {
		indexed[tool.Name()] = tool
	}
	return binding, indexed
}

func triageAttemptReadTool(t *testing.T, tool tools.Tool, arguments any) triageAttemptToolObservation {
	t.Helper()
	result, err := tool.Execute(context.Background(), rolePipelineJSON(t, arguments))
	if err != nil {
		t.Fatal(tool.Name(), err)
	}
	for _, private := range []string{"PRIVATE", "claim_id", "epoch", "request_key", "snapshot_sha256", "fixture.invalid", "/fixture"} {
		if strings.Contains(result.Content, private) {
			t.Fatal("private execution metadata escaped", private)
		}
	}
	var observed triageAttemptToolObservation
	if err := json.Unmarshal([]byte(result.Content), &observed); err != nil {
		t.Fatal(err)
	}
	return observed
}

func TestLiveTriageAttemptToolsRepeatAcceptedWorkWithoutAnotherSend(t *testing.T) {
	f := newAttemptE2EFixtureWithOptions(t, attemptE2EOptions{noAttempt: true})
	_, bound := triageAttemptE2ETools(t, f)
	request := map[string]any{"finding_ref": f.source.FindingID, "run_ref": f.source.OccurrenceRunID, "runs": 3}
	f.base.store.loseNext.Store(true)
	first := triageAttemptReadTool(t, bound["reproduce_finding"], request)
	terminal := triageAttemptReadTool(t, bound["wait_reproduction_attempt"], map[string]any{"attempt_ref": first.AttemptRef, "wait_ms": 5000})
	if terminal.AttemptRef != first.AttemptRef || terminal.FindingRef != f.source.FindingID || terminal.EvidenceRef != f.source.EvidenceID || terminal.RunRef != f.source.OccurrenceRunID || terminal.State != contract.AttemptCompleted || terminal.Result.Verdict != "reproduced" || terminal.Result.Runs != 3 || terminal.Result.CompletedRuns != 3 || terminal.Result.MatchedRuns != 3 || terminal.Result.HealthyControls != 6 {
		t.Fatal("tool lost factual result or immutable references", first, terminal)
	}
	again := triageAttemptReadTool(t, bound["reproduce_finding"], request)
	if !reflect.DeepEqual(terminal, again) {
		t.Fatal("repeat changed completed history", again)
	}
	request["runs"] = 4
	if _, err := bound["reproduce_finding"].Execute(context.Background(), rolePipelineJSON(t, request)); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("changed runs admitted another attempt", err)
	}
	records, err := f.service.ListReproductionAttempts(context.Background(), f.task, contract.MaxTaskAttempts, 0)
	if err != nil || len(records) != 1 || records[0].ID != first.AttemptRef || records[0].Source != f.source {
		t.Fatal("retry created another reservation or changed source", records, err)
	}
	attemptE2EAssertAccounting(t, f, 9)
}

func TestLiveTriageAttemptToolStopCancelsActualResponseWork(t *testing.T) {
	f := newAttemptE2EFixtureWithOptions(t, attemptE2EOptions{noAttempt: true})
	_, bound := triageAttemptE2ETools(t, f)
	body := &attemptE2EBlockingBody{started: make(chan struct{}), cancelled: make(chan struct{}), allowExit: make(chan struct{}), closed: make(chan struct{})}
	release := sync.OnceFunc(func() { close(body.allowExit) })
	defer release()
	f.transport = func(request *http.Request) (*http.Response, error) {
		body.ctx = request.Context()
		response := attemptE2EResponse(request, http.StatusOK)
		response.Body = body
		return response, nil
	}
	started := triageAttemptReadTool(t, bound["reproduce_finding"], map[string]any{"finding_ref": f.source.FindingID, "run_ref": f.source.OccurrenceRunID, "runs": 3})
	select {
	case <-body.started:
	case <-time.After(5 * time.Second):
		t.Fatal("accepted attempt did not enter actual response work")
	}
	stopped := triageAttemptReadTool(t, bound["stop_reproduction"], map[string]any{"attempt_ref": started.AttemptRef})
	if !stopped.CancelRequested || stopped.Result.Verdict != "unknown" || stopped.State.Terminal() {
		t.Fatal("Stop invented a terminal result before response exit", stopped)
	}
	select {
	case <-body.cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("tool Stop did not cancel the response context")
	}
	release()
	terminal := triageAttemptReadTool(t, bound["wait_reproduction_attempt"], map[string]any{"attempt_ref": started.AttemptRef, "wait_ms": 5000})
	if terminal.State != contract.AttemptCancelled || terminal.Result.Verdict != "unknown" || terminal.Result.CompletionReason != "cancelled" {
		t.Fatal("cancelled attempt became a detector verdict", terminal)
	}
	attemptE2EAssertAccounting(t, f, 1)
}

func TestLiveTriageAttemptToolsRejectAnotherDelegationInSameTask(t *testing.T) {
	f := newAttemptE2EFixtureWithOptions(t, attemptE2EOptions{noAttempt: true})
	_, bound := triageAttemptE2ETools(t, f)
	first := triageAttemptReadTool(t, bound["reproduce_finding"], map[string]any{"finding_ref": f.source.FindingID, "run_ref": f.source.OccurrenceRunID, "runs": 3})
	terminal := triageAttemptReadTool(t, bound["wait_reproduction_attempt"], map[string]any{"attempt_ref": first.AttemptRef, "wait_ms": 5000})
	ctx := context.Background()
	view, err := f.service.Get(ctx, f.task)
	if err != nil {
		t.Fatal(err)
	}
	doc := view.Document
	delegation := doc.Delegations[f.base.delegate]
	step := doc.Steps[delegation.StepID]
	step.ID, delegation.ID = uuid.NewString(), uuid.NewString()
	delegation.StepID = step.ID
	input, err := roles.ParseInput("triage", delegation.Execution.Input)
	if err != nil {
		t.Fatal(err)
	}
	input.StepID = step.ID
	execution := *delegation.Execution
	execution.Input = rolePipelineJSON(t, input)
	execution.InputSHA256 = fuzzerSHA(execution.Input)
	execution.ClaimID = uuid.NewString()
	delegation.Execution = &execution
	doc.Steps[step.ID], doc.Delegations[delegation.ID] = step, delegation
	doc.Plans[0].Steps = append(doc.Plans[0].Steps, step)
	doc.Task.Revision++
	doc.LastSeq++
	receipt := contract.Receipt{TaskID: f.task, KeyHash: uuid.NewString(), Fingerprint: uuid.NewString(), Kind: "test_fixture", EntityID: delegation.ID, Revision: doc.Task.Revision, Seq: doc.LastSeq}
	doc.Receipts[receipt.KeyHash] = receipt
	if _, err := f.store.Save(ctx, contract.Write{Document: doc, ExpectedRevision: view.Document.Task.Revision, Receipt: receipt}); err != nil {
		t.Fatal(err)
	}
	f.base.delegate = delegation.ID
	_, foreign := triageAttemptE2ETools(t, f)
	for _, name := range []string{"get_reproduction_attempt", "wait_reproduction_attempt", "stop_reproduction"} {
		if _, err := foreign[name].Execute(ctx, rolePipelineJSON(t, map[string]string{"attempt_ref": first.AttemptRef})); !errors.Is(err, contract.ErrPermission) {
			t.Fatal("same-task foreign owner reached attempt", name, err)
		}
	}
	after := triageAttemptReadTool(t, bound["get_reproduction_attempt"], map[string]string{"attempt_ref": first.AttemptRef})
	if !reflect.DeepEqual(terminal, after) {
		t.Fatal("foreign observation or Stop changed the original attempt", after)
	}
	attemptE2EAssertAccounting(t, f, 9)
}

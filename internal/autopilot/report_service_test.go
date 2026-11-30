package autopilot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
)

func reportServiceReconResult(t *testing.T) *contract.RoleResult {
	t.Helper()
	return &contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Selected inventory inspected", Data: factoryJSON(t, roles.ReconData{OperationRefs: []string{}, ExchangeRefs: []string{}, SetupDependencies: []roles.SetupDependency{}, Coverage: roles.Coverage{UsableOperationRefs: []string{}, MissingInputs: []string{}}}), Limitations: []string{}, Questions: []string{}}
}

func reportServiceCompletedRecon(t *testing.T) fixture {
	t.Helper()
	f := foundation(t, true, 1)
	d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("recon"), PlanVersion: 1, StepID: f.steps[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("recon-result"), DelegationID: d.EntityID, Status: "completed", Result: reportServiceReconResult(t)}); err != nil {
		t.Fatal(err)
	}
	return f
}

func reportServiceEmptyPorts(t *testing.T) ReportCapturePorts {
	t.Helper()
	unexpected := func() { t.Error("zero-run source attempted a live execution read") }
	return ReportCapturePorts{
		Run: func(context.Context, string, string) (contract.ReportRun, error) {
			unexpected()
			return contract.ReportRun{}, contract.ErrInvalid
		},
		Findings: func(context.Context, string, string, int, int) ([]string, error) {
			unexpected()
			return nil, contract.ErrInvalid
		},
		Finding: func(context.Context, string, string, string, []string) (contract.ReportFinding, error) {
			unexpected()
			return contract.ReportFinding{}, contract.ErrInvalid
		},
	}
}

func reportServiceCapture(t *testing.T, f fixture, ports ReportCapturePorts) *contract.Snapshot {
	t.Helper()
	snapshot, err := f.service.CaptureTaskReportSource(context.Background(), f.id, uuid.NewString(), ports)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

// These bounded ports model authoritative saved run facts. They never open a
// target connection or substitute the finding's original discovery run.
func reportServiceRunPorts(t *testing.T, f fixture, count int) (ReportCapturePorts, *[]string, *int) {
	t.Helper()
	campaign, runs := uuid.NewString(), []string{uuid.NewString(), uuid.NewString()}
	ids := make([]string, count)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	sort.Strings(ids)
	byRun := map[string][]string{}
	if count >= 20 {
		byRun[runs[0]], byRun[runs[1]] = ids[:count-10], ids[10:]
	} else {
		byRun[runs[0]], byRun[runs[1]] = ids, ids
	}
	f.store.mu.Lock()
	view := f.store.docs[f.id]
	view.Document.FuzzerSteps = map[string]contract.FuzzerStep{}
	for _, run := range runs {
		step, action, resource := uuid.NewString(), uuid.NewString(), uuid.NewString()
		view.Document.Steps[step] = contract.Step{ID: step, Role: "fuzzer", Objective: "Saved fixture run", Status: "completed", DependsOn: []string{}}
		view.Document.FuzzerSteps[step] = contract.FuzzerStep{StepID: step, CampaignID: campaign, RunID: run, RunStatus: "FINISHED", OperationRefs: []string{}, CredentialRefs: []string{}}
		view.Document.Actions[action] = contract.Action{ID: action, StepID: step, Kind: "campaign_start", Status: "completed"}
		view.Document.Resources[resource] = contract.Resource{ID: resource, ActionID: action, Kind: "run", ResourceID: campaign, RunID: run, Status: "terminal"}
	}
	view.Document.Task.Usage.TargetAttempts = 9
	f.store.docs[f.id] = view
	f.store.mu.Unlock()
	reads := 0
	ports := ReportCapturePorts{
		Run: func(_ context.Context, gotCampaign, run string) (contract.ReportRun, error) {
			reads++
			if gotCampaign != campaign || byRun[run] == nil {
				return contract.ReportRun{}, contract.ErrPermission
			}
			return contract.ReportRun{CampaignRef: campaign, RunRef: run, Status: "FINISHED", StatisticsAvailable: true, TestsTotal: 100, RawFindings: 200}, nil
		},
		Findings: func(_ context.Context, gotCampaign, run string, limit, offset int) ([]string, error) {
			reads++
			if gotCampaign != campaign || byRun[run] == nil || limit != 50 {
				return nil, contract.ErrPermission
			}
			if offset >= len(byRun[run]) {
				return []string{}, nil
			}
			return append([]string{}, byRun[run][offset:min(offset+limit, len(byRun[run]))]...), nil
		},
		Finding: func(_ context.Context, sourceID, gotCampaign, finding string, occurrenceRuns []string) (contract.ReportFinding, error) {
			reads++
			if gotCampaign != campaign {
				return contract.ReportFinding{}, contract.ErrPermission
			}
			for _, run := range occurrenceRuns {
				if !triageMember(byRun[run], finding) {
					return contract.ReportFinding{}, contract.ErrPermission
				}
			}
			return contract.ReportFinding{FindingRef: finding, RunRefs: append([]string{}, occurrenceRuns...), Type: "SERVER_ERROR", Status: "CONFIRMED", Severity: "HIGH", EvidenceRef: uuid.NewSHA1(uuid.MustParse(sourceID), []byte(finding)).String(), EvidenceState: "ready", Evidence: json.RawMessage(`{"state":"ready","samples":[]}`)}, nil
		},
	}
	return ports, &ids, &reads
}

func reportServiceSavedReporter(t *testing.T, f fixture, sourceID, status string, result *contract.RoleResult) string {
	t.Helper()
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	view := f.store.docs[f.id]
	stepID, delegationID := uuid.NewString(), uuid.NewString()
	input := roles.Input{SchemaVersion: 1, TaskID: f.id, PlanVersion: view.Document.Task.PlanVersion, StepID: stepID, RoleID: "reporter", Objective: "Prioritize the frozen source", ConstraintsRef: f.constraints, Input: roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: sourceID}}}}
	raw := factoryJSON(t, input)
	view.Document.Steps[stepID] = contract.Step{ID: stepID, Role: "reporter", Objective: input.Objective, Status: status, DependsOn: []string{}}
	view.Document.Delegations[delegationID] = contract.Delegation{ID: delegationID, StepID: stepID, PlanVersion: view.Document.Task.PlanVersion, Epoch: f.service.epoch, Status: status, Result: result, Execution: &contract.DelegationExecution{ClaimID: uuid.NewString(), RoleID: "reporter", Input: raw, InputSHA256: fuzzerDigest(raw), ProfileSHA256: strings.Repeat("a", 64), BackendID: "local", ModelIdentity: "openai/fixture"}}
	f.store.docs[f.id] = view
	return delegationID
}

func TestReportServiceZeroFindingsFallbackPreservesCompletionPostconditions(t *testing.T) {
	for _, complete := range []bool{false, true} {
		t.Run(map[bool]string{false: "unfinished_required_analysis", true: "verified_goal"}[complete], func(t *testing.T) {
			f := foundation(t, true, 1)
			if complete {
				f = reportServiceCompletedRecon(t)
			}
			source := reportServiceCapture(t, f, reportServiceEmptyPorts(t))
			failedReporter := reportServiceSavedReporter(t, f, source.ID, "failed", nil)
			published, err := f.service.PublishTaskReport(context.Background(), PublishTaskReportRequest{TaskID: f.id, SourceRef: source.ID, ReporterDelegationRef: failedReporter})
			if err != nil {
				t.Fatal(err)
			}
			report, err := f.service.GetTaskReport(context.Background(), f.id, published.ID)
			if err != nil || !report.Fallback || report.CompletionEligible != complete || report.Summary == "" {
				t.Fatal(report, err)
			}
			page, total, err := f.service.TaskReportManifest(context.Background(), f.id, published.ID, 50, 0)
			if err != nil || page == nil || len(page) != 0 || total != 0 {
				t.Fatal(page, total, err)
			}
			state := contract.Completed
			if !complete {
				if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("false-completed"), State: contract.Completed, ReportRef: published.ID}); !errors.Is(err, contract.ErrConflict) {
					t.Fatal("report writing erased unfinished goal", err)
				}
				state = contract.Partial
			}
			if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("finish"), State: state, ReportRef: published.ID}); err != nil {
				t.Fatal(err)
			}
			view, _ := f.service.Get(context.Background(), f.id)
			if view.Document.Task.State != state || view.Document.Task.ReportRef != published.ID {
				t.Fatal(view.Document.Task)
			}
		})
	}
}

func TestReportServiceCompleteManifestCountersAndFrozenRetry(t *testing.T) {
	f := reportServiceCompletedRecon(t)
	ports, ids, reads := reportServiceRunPorts(t, f, 80)
	f.store.mu.Lock()
	unsafeGoal := f.store.docs[f.id]
	unsafeGoal.Document.Task.Goal = `<img src=x onerror="user-content">`
	f.store.docs[f.id] = unsafeGoal
	f.store.mu.Unlock()
	snapshot := reportServiceCapture(t, f, ports)
	source, _, err := f.service.GetReportSource(context.Background(), f.id, snapshot.ID)
	if err != nil || source.UniqueFindings != 80 || source.FindingRunAssociations != 140 || source.RawFindings != 400 || source.Usage.TargetAttempts != 9 {
		t.Fatal(source, err)
	}
	beforeReads := *reads
	broken := ports
	broken.Run = func(context.Context, string, string) (contract.ReportRun, error) {
		t.Error("capture retry reopened live run")
		return contract.ReportRun{}, contract.ErrNotFound
	}
	repeated, err := f.service.CaptureTaskReportSource(context.Background(), f.id, snapshot.ID, broken)
	if err != nil || !bytes.Equal(repeated.Content, snapshot.Content) || repeated.SHA256 != snapshot.SHA256 || *reads != beforeReads {
		t.Fatal("capture changed its first source", repeated, err)
	}
	candidate := reporterCandidate(t, *source)
	candidate.Summary = `<script>alert("model")</script>`
	delegation := reportServiceSavedReporter(t, f, snapshot.ID, "completed", candidate)
	// Inference accounting closes after source capture. Changing this counter
	// does not rewrite the earlier factual source or its digest.
	f.store.mu.Lock()
	view := f.store.docs[f.id]
	view.Document.Task.Usage.ModelCalls = 7
	view.Document.Task.Usage.InputTokens = 1234
	f.store.docs[f.id] = view
	f.store.mu.Unlock()
	published, err := f.service.PublishTaskReport(context.Background(), PublishTaskReportRequest{TaskID: f.id, SourceRef: snapshot.ID, ReporterDelegationRef: delegation})
	if err != nil {
		t.Fatal(err)
	}
	report, err := f.service.GetTaskReport(context.Background(), f.id, published.ID)
	if err != nil || report.Fallback || report.Accounting.ModelCalls != 7 || report.SourceSHA256 != snapshot.SHA256 || len(report.PriorityFindingIDs) != 1 {
		t.Fatal(report, err)
	}
	seen := []string{}
	for offset := 0; offset < 80; offset += 17 {
		page, total, err := f.service.TaskReportManifest(context.Background(), f.id, published.ID, 17, offset)
		if err != nil || total != 80 || page == nil {
			t.Fatal(page, total, err)
		}
		for _, finding := range page {
			if finding.Evidence != nil {
				t.Fatal("manifest included full evidence")
			}
			seen = append(seen, finding.FindingRef)
		}
	}
	if len(seen) != 80 || seen[0] != report.PriorityFindingIDs[0] {
		t.Fatal("priority filtered the complete manifest", seen)
	}
	expectedOrder := append([]string{(*ids)[79]}, (*ids)[:79]...)
	if !reflect.DeepEqual(seen, expectedOrder) {
		t.Fatal("priority changed the stable order of remaining findings")
	}
	sort.Strings(seen)
	if !reflect.DeepEqual(seen, *ids) {
		t.Fatal("saved manifest omitted non-priority findings")
	}
	html, err := f.service.RenderTaskReportSummary(context.Background(), f.id, published.ID)
	if err != nil || strings.Contains(html, "<script>") || strings.Contains(html, "<img") || !strings.Contains(html, "&lt;script&gt;") || !strings.Contains(html, "&lt;img") || !strings.Contains(html, "Finding/run associations") {
		t.Fatal(html, err)
	}
	if _, err := f.service.ExportTaskReport(context.Background(), f.id, published.ID, 128); !errors.Is(err, contract.ErrLimit) {
		t.Fatal("large optional export did not fail explicitly", err)
	}
	still, err := f.service.GetTaskReport(context.Background(), f.id, published.ID)
	if err != nil || still.Summary != report.Summary {
		t.Fatal("export failure lost mandatory summary", still, err)
	}
	exported, err := f.service.ExportTaskReport(context.Background(), f.id, published.ID, 8<<20)
	if err != nil || bytes.Contains(exported, []byte("<script>")) || !bytes.Contains(exported, []byte(`\u003cscript\u003e`)) {
		t.Fatal("JSON export did not escape model text", err)
	}
	frozen, _, _ := f.service.GetReportSource(context.Background(), f.id, snapshot.ID)
	if frozen.Usage.ModelCalls != 0 || !reflect.DeepEqual(frozen.Findings, source.Findings) {
		t.Fatal("final accounting changed frozen source")
	}
}

func TestReportServiceQuestionPayloadKeepsSummaryBounded(t *testing.T) {
	f := reportServiceCompletedRecon(t)
	source := reportServiceCapture(t, f, reportServiceEmptyPorts(t))
	question := strings.Repeat("\x01", 2048)
	for i := 0; i < 8; i++ {
		if _, err := f.service.AskQuestion(context.Background(), MessageRequest{Command: f.cmd(fmt.Sprintf("bounded-question-%d", i)), Text: question}); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := f.service.PublishTaskReport(context.Background(), PublishTaskReportRequest{TaskID: f.id, SourceRef: source.ID})
	if err != nil {
		t.Fatal("question volume prevented mandatory summary", err)
	}
	report, err := f.service.GetTaskReport(context.Background(), f.id, snapshot.ID)
	if err != nil || len(snapshot.Content) > contract.MaxTaskReportBytes || report.QuestionCount != 8 || len(report.QuestionRefs) != 8 || len(report.Questions) >= report.QuestionCount || !slices.Contains(report.Limitations, "question_output_limit") || report.CompletionEligible {
		t.Fatal("question limit lost facts or allowed completion", report, err)
	}
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil || len(view.Document.Messages) != 8 {
		t.Fatal("question limit rewrote task history", err)
	}
	for _, message := range view.Document.Messages {
		if message.Text != question {
			t.Fatal("full question text was lost")
		}
	}
}

func TestReportServiceCapturePinsInputAndConstraintIdentities(t *testing.T) {
	f, inputID := selectedPlannerFixture(t)
	f.steps = f.steps[:1]
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: strictPlannerPlan(f)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	completeReconDependency(t, f)
	snapshot := reportServiceCapture(t, f, reportServiceEmptyPorts(t))
	source, _, err := f.service.GetReportSource(context.Background(), f.id, snapshot.ID)
	if err != nil || len(source.Inputs) != 1 || len(source.Constraints) != 1 {
		t.Fatal(source, err)
	}
	input, _ := f.service.GetSnapshot(context.Background(), f.id, inputID)
	policy, _ := f.service.GetSnapshot(context.Background(), f.id, f.constraints)
	if source.Inputs[0].Ref != inputID || source.Inputs[0].SHA256 != input.SHA256 || !source.Inputs[0].Available || source.Constraints[0].Ref != f.constraints || source.Constraints[0].SHA256 != policy.SHA256 || !bytes.Equal(source.Constraints[0].Policy, policy.Content) {
		t.Fatal("report substituted live or unrelated input identity", source.Inputs, source.Constraints)
	}
	if bytes.Contains(snapshot.Content, input.Content) {
		t.Fatal("report copied private input bytes instead of their identity")
	}
}

func TestReportServiceCaptureWaitsForOwnedWorkAndObservationDrain(t *testing.T) {
	for _, active := range []string{"action", "resource", "planner", "delegation", "cleanup", "fuzzer_observation"} {
		t.Run(active, func(t *testing.T) {
			f := reportServiceCompletedRecon(t)
			f.store.mu.Lock()
			view := f.store.docs[f.id]
			switch active {
			case "action":
				id := uuid.NewString()
				view.Document.Actions[id] = contract.Action{ID: id, StepID: f.steps[0].ID, Kind: "campaign_start", Status: "accepted"}
			case "resource":
				id := uuid.NewString()
				view.Document.Resources[id] = contract.Resource{ID: id, Kind: "run", Status: "unknown"}
			case "planner":
				id := uuid.NewString()
				view.Document.PlannerTurns = map[string]contract.PlannerTurn{id: {ID: id, Status: "running"}}
			case "fuzzer_observation":
				view.Document.FuzzerSteps = map[string]contract.FuzzerStep{f.steps[0].ID: {StepID: f.steps[0].ID, ObservationPending: true}}
			default:
				for id, d := range view.Document.Delegations {
					if active == "delegation" {
						d.Status = "running"
					} else {
						d.CleanupPending = true
						d.Execution = &contract.DelegationExecution{RoleID: "recon"}
					}
					view.Document.Delegations[id] = d
				}
			}
			f.store.docs[f.id] = view
			f.store.mu.Unlock()
			if _, err := f.service.CaptureTaskReportSource(context.Background(), f.id, uuid.NewString(), reportServiceEmptyPorts(t)); !errors.Is(err, contract.ErrConflict) {
				t.Fatal("capture raced an owned worker", active, err)
			}
		})
	}
}

func TestReportServiceRejectsStaleGoalAndInputIdentity(t *testing.T) {
	for _, change := range []string{"goal", "inputs", "limits"} {
		t.Run(change, func(t *testing.T) {
			f := reportServiceCompletedRecon(t)
			snapshot := reportServiceCapture(t, f, reportServiceEmptyPorts(t))
			if change == "goal" {
				if _, err := f.service.ReviseGoal(context.Background(), ReviseGoalRequest{Command: f.cmd("new-goal"), Goal: "Review a newly selected goal", Reason: "Explicit user revision", SupersededRequiredStepIDs: []string{}}); err != nil {
					t.Fatal(err)
				}
			} else {
				f.store.mu.Lock()
				view := f.store.docs[f.id]
				if change == "inputs" {
					view.Document.Task.InputRefs = []string{uuid.NewString()}
				} else {
					view.Document.Task.Limits.TargetAttempts++
				}
				f.store.docs[f.id] = view
				f.store.mu.Unlock()
			}
			if err := f.service.ValidateReportSource(context.Background(), f.id, snapshot.ID); !errors.Is(err, contract.ErrConflict) {
				t.Fatal("stale source accepted as current", err)
			}
			if _, err := f.service.PublishTaskReport(context.Background(), PublishTaskReportRequest{TaskID: f.id, SourceRef: snapshot.ID}); !errors.Is(err, contract.ErrConflict) {
				t.Fatal("stale source finalized new facts", err)
			}
			current, err := f.service.GetSnapshot(context.Background(), f.id, snapshot.ID)
			if err != nil || !bytes.Equal(current.Content, snapshot.Content) {
				t.Fatal("stale detection rewrote original source", err)
			}
		})
	}
}

func TestReportServiceOversizedManifestStillSavesExplicitPartialSummary(t *testing.T) {
	f := reportServiceCompletedRecon(t)
	ports, _, _ := reportServiceRunPorts(t, f, contract.MaxReportFindings+1)
	snapshot := reportServiceCapture(t, f, ports)
	source, _, err := f.service.GetReportSource(context.Background(), f.id, snapshot.ID)
	if err != nil || source.ManifestComplete || source.CountsExact || source.UniqueFindings <= contract.MaxReportFindings || len(source.Findings) != 0 || !triageMember(source.Gaps, "finding_manifest_limit") {
		t.Fatal("overflow did not retain an honest bounded source", source, err)
	}
	published, err := f.service.PublishTaskReport(context.Background(), PublishTaskReportRequest{TaskID: f.id, SourceRef: snapshot.ID})
	if err != nil {
		t.Fatal(err)
	}
	report, err := f.service.GetTaskReport(context.Background(), f.id, published.ID)
	if err != nil || !report.Fallback || report.CompletionEligible || report.Summary == "" {
		t.Fatal("overflow lost mandatory partial summary", report, err)
	}
	if _, _, err := f.service.TaskReportManifest(context.Background(), f.id, published.ID, 50, 0); !errors.Is(err, contract.ErrLimit) {
		t.Fatal("incomplete source advertised a complete manifest", err)
	}
	if _, err := f.service.ExportTaskReport(context.Background(), f.id, published.ID, 8<<20); !errors.Is(err, contract.ErrLimit) {
		t.Fatal("incomplete source advertised a complete export", err)
	}
	if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("false-completed"), State: contract.Completed, ReportRef: published.ID}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("incomplete counts satisfied goal", err)
	}
	if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("partial"), State: contract.Partial, ReportRef: published.ID}); err != nil {
		t.Fatal(err)
	}
}

func TestReportServiceLargeConstraintHistoryPreservesBoundedSourceAndCompleteManifest(t *testing.T) {
	f := reportServiceCompletedRecon(t)
	ports, _, _ := reportServiceRunPorts(t, f, 2000)
	approved, err := f.service.GetSnapshot(context.Background(), f.id, f.constraints)
	if err != nil {
		t.Fatal(err)
	}
	expectedDigests := map[string]string{f.constraints: approved.SHA256}
	history := []string{f.constraints}
	// These storage fixtures exercise the report byte boundary independently of
	// policy parsing. Every retained envelope has exact, available JSON bytes and
	// a verified SHA-256; the actual approved execution policy remains unchanged.
	policy := factoryJSON(t, map[string]string{"retained_fixture_policy": strings.Repeat("x", (64<<10)-128)})
	digest := sha256.Sum256(policy)
	policySHA := hex.EncodeToString(digest[:])
	f.store.mu.Lock()
	view := f.store.docs[f.id]
	for range 55 {
		id := uuid.NewString()
		history = append(history, id)
		expectedDigests[id] = policySHA
		f.store.snapshots[f.id+id] = contract.Snapshot{ID: id, TaskID: f.id, Kind: "constraints", SHA256: policySHA, Content: append([]byte(nil), policy...), Available: true, ExpiresAt: time.Now().Add(time.Hour)}
	}
	view.Document.ConstraintHistory = append([]string{}, history...)
	f.store.docs[f.id] = view
	f.store.mu.Unlock()
	snapshot := reportServiceCapture(t, f, ports)
	source, _, err := f.service.GetReportSource(context.Background(), f.id, snapshot.ID)
	if err != nil || len(snapshot.Content) > contract.MaxSnapshotBytes || !source.ManifestComplete || !source.CountsExact || len(source.Findings) != 2000 || len(source.Constraints) != len(expectedDigests) || !reflect.DeepEqual(source.ConstraintHistory, history) {
		t.Fatal("large policy history lost bounded source or finding manifest", err)
	}
	if !triageMember(source.Gaps, "policy_output_limit") || triageMember(source.Gaps, "manifest_output_limit") || triageMember(source.Gaps, "analysis_output_limit") {
		t.Fatal("policy omission was not explicit or removed unrelated source data", source.Gaps)
	}
	for _, identity := range source.Constraints {
		if len(identity.Policy) != 0 || !identity.Available || identity.SHA256 != expectedDigests[identity.Ref] {
			t.Fatal("bounded source lost immutable policy identity", identity.Ref, identity.SHA256)
		}
	}
	published, err := f.service.PublishTaskReport(context.Background(), PublishTaskReportRequest{TaskID: f.id, SourceRef: snapshot.ID})
	if err != nil {
		t.Fatal("policy byte limit prevented the mandatory factual report", err)
	}
	report, err := f.service.GetTaskReport(context.Background(), f.id, published.ID)
	if err != nil || !report.Fallback || report.CompletionEligible || report.Summary == "" || !triageMember(report.Limitations, "policy_output_limit") {
		t.Fatal("bounded fallback concealed omitted policy details", report, err)
	}
	page, total, err := f.service.TaskReportManifest(context.Background(), f.id, published.ID, 50, 0)
	if err != nil || len(page) != 50 || total != 2000 {
		t.Fatal("policy trimming unnecessarily removed the complete manifest", len(page), total, err)
	}
	if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("partial"), State: contract.Partial, ReportRef: published.ID}); err != nil {
		t.Fatal(err)
	}
}

func TestReportServiceNewGoalCannotReuseOldCompletedAnalysis(t *testing.T) {
	f := reportServiceCompletedRecon(t)
	if _, err := f.service.ReviseGoal(context.Background(), ReviseGoalRequest{Command: f.cmd("new-goal"), Goal: "Inspect additional selected inputs", Reason: "Explicit user goal change", SupersededRequiredStepIDs: []string{}}); err != nil {
		t.Fatal(err)
	}
	snapshot := reportServiceCapture(t, f, reportServiceEmptyPorts(t))
	published, err := f.service.PublishTaskReport(context.Background(), PublishTaskReportRequest{TaskID: f.id, SourceRef: snapshot.ID})
	if err != nil {
		t.Fatal(err)
	}
	report, err := f.service.GetTaskReport(context.Background(), f.id, published.ID)
	if err != nil || report.CompletionEligible {
		t.Fatal("old completed analysis satisfied a revised goal", report, err)
	}
	if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("false-completed"), State: contract.Completed, ReportRef: published.ID}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
}

type reportServiceAckStore struct {
	*memoryStore
	loseSeal     bool
	loseSnapshot bool
	sealWrites   int
	reportWrites []contract.Snapshot
}

func (s *reportServiceAckStore) Save(ctx context.Context, write contract.Write) (contract.Receipt, error) {
	receipt, err := s.memoryStore.Save(ctx, write)
	if write.Receipt.Kind == "report_sealed" && err == nil {
		s.sealWrites++
		if s.loseSeal {
			s.loseSeal = false
			return contract.Receipt{}, context.DeadlineExceeded
		}
	}
	return receipt, err
}

func (s *reportServiceAckStore) PutSnapshot(ctx context.Context, snapshot contract.Snapshot, epoch string) error {
	err := s.memoryStore.PutSnapshot(ctx, snapshot, epoch)
	if snapshot.Kind == "task_report" && err == nil {
		s.reportWrites = append(s.reportWrites, copyJSON(snapshot))
		if s.loseSnapshot {
			s.loseSnapshot = false
			return context.DeadlineExceeded
		}
	}
	return err
}

func TestReportServiceLostAcknowledgementRetainsExactSealAndBody(t *testing.T) {
	for _, phase := range []string{"seal", "snapshot"} {
		t.Run(phase, func(t *testing.T) {
			f := reportServiceCompletedRecon(t)
			source := reportServiceCapture(t, f, reportServiceEmptyPorts(t))
			store := &reportServiceAckStore{memoryStore: f.store, loseSeal: phase == "seal", loseSnapshot: phase == "snapshot"}
			f.service.store = store
			req := PublishTaskReportRequest{TaskID: f.id, SourceRef: source.ID}
			first, err := f.service.PublishTaskReport(context.Background(), req)
			if phase == "snapshot" && err == nil {
				t.Fatal("unconfirmed snapshot acknowledgement was hidden")
			}
			if phase == "seal" && (err != nil || first == nil) {
				t.Fatal(first, err)
			}
			view, _ := f.service.Get(context.Background(), f.id)
			if view.Document.ReportSeal == nil {
				t.Fatal("exact output bytes were not sealed before publishing")
			}
			body := append([]byte(nil), view.Document.ReportSeal.Body...)
			repeated, err := f.service.PublishTaskReport(context.Background(), req)
			if err != nil || !bytes.Equal(repeated.Content, body) || store.sealWrites != 1 {
				t.Fatal(repeated, err, store.sealWrites)
			}
			for _, write := range store.reportWrites {
				if write.ID != repeated.ID || !bytes.Equal(write.Content, body) {
					t.Fatal("persistence retry changed report identity or facts")
				}
			}
			if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("late-work"), Text: "New work after accounting seal"}); !errors.Is(err, contract.ErrConflict) {
				t.Fatal("accounting seal admitted new ordinary work", err)
			}
			if _, err := f.service.PublishTaskReport(context.Background(), PublishTaskReportRequest{TaskID: f.id, SourceRef: uuid.NewString()}); !errors.Is(err, contract.ErrConflict) {
				t.Fatal("sealed task accepted a different source", err)
			}
		})
	}
}

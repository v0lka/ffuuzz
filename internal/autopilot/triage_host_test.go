package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
	"github.com/v0lka/sp4rk/tools"
)

type triageBackend struct {
	info          TriageInputInfo
	details       map[string]TriageFindingDetail
	evidence      map[string]TriageFindingEvidence
	detailReads   int
	evidenceReads int
}

func triageFixture(t *testing.T) (fixture, RoleBinding, *TriageHost, *triageBackend) {
	t.Helper()
	f := foundation(t, false, 1)
	f.steps[0].Role = "triage"
	f.constraints = addPolicy(t, f, strings.Replace(fixturePolicy, `"recon":["inspect_inputs"]`, `"triage":["list_findings","get_finding_detail","get_finding_evidence"]`, 1))
	snapshot := uuid.NewString()
	if err := f.service.PutSnapshot(context.Background(), contract.Snapshot{ID: snapshot, TaskID: f.id, Kind: "input", Content: []byte(`{"selected":true}`), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.SelectInputs(context.Background(), SelectInputsRequest{Command: f.cmd("selected"), InputRefs: []string{snapshot}, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	producer := contract.Step{ID: uuid.NewString(), Role: "fuzzer", Objective: "Retain a source result for the read-only Triage adapter fixture", Input: factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "snapshot", ID: snapshot}}}), DependsOn: []string{}, Required: true}
	f.steps[0].Input = factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "step_result", StepID: producer.ID}}})
	f.steps[0].DependsOn = []string{producer.ID}
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: append(append([]contract.Step{}, f.steps...), producer)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	// This host unit fixture supplies the frozen evidence through its read ports.
	// Arrange a typed completed dependency without creating target work; the CLI
	// integration suite separately verifies real owned Fuzzer run provenance.
	source, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("source-delegate"), StepID: producer.ID, PlanVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	result := readyResult()
	result.Data = factoryJSON(t, roles.FuzzerData{OperationRefs: []string{uuid.NewString()}, CampaignRefs: []string{uuid.NewString()}, RunRefs: []string{uuid.NewString()}, StatisticsRefs: []string{}, FindingRefs: []string{}, CompletionCondition: "run_terminal"})
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("source-complete"), DelegationID: source.EntityID, Status: "completed", Result: result}); err != nil {
		t.Fatal(err)
	}
	input := roles.Input{SchemaVersion: 1, TaskID: f.id, StepID: f.steps[0].ID, RoleID: "triage", PlanVersion: 1, Objective: f.steps[0].Objective, ConstraintsRef: f.constraints, Input: roles.RoleInput{Sources: []roles.Source{{Kind: "step_result", ID: source.EntityID}}}}
	raw := factoryJSON(t, input)
	d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("delegate"), StepID: f.steps[0].ID, PlanVersion: 1, Execution: &contract.DelegationExecution{ClaimID: uuid.NewString(), RoleID: "triage", BackendID: "local", ModelIdentity: "openai/fixture", ProfileSHA256: strings.Repeat("a", 64), InputSHA256: fuzzerDigest(raw), Input: raw}})
	if err != nil {
		t.Fatal(err)
	}
	binding := RoleBinding{TaskID: f.id, DelegationID: d.EntityID, StepID: f.steps[0].ID, RoleID: "triage", PlanVersion: 1, Input: input}
	backend := &triageBackend{info: TriageInputInfo{FindingRefs: []string{uuid.NewString(), uuid.NewString()}, RunRefs: []string{uuid.NewString()}}, details: map[string]TriageFindingDetail{}, evidence: map[string]TriageFindingEvidence{}}
	for _, finding := range backend.info.FindingRefs {
		backend.details[finding] = TriageFindingDetail{FindingRef: finding, RunRefs: append([]string{}, backend.info.RunRefs...), Type: "SERVER_ERROR", HistoricalStatus: "CONFIRMED", Severity: "HIGH", HistoricalReproduceStatus: "NOT_REPRODUCED", HistoricalReproduceVerdict: "not_reproduced"}
		backend.evidence[finding] = TriageFindingEvidence{EvidenceRef: uuid.NewString(), FindingRef: finding, RunRefs: append([]string{}, backend.info.RunRefs...), ArtifactRef: uuid.NewString(), ArtifactState: "READY", ArtifactSHA256: strings.Repeat("b", 64), ArtifactRunRef: uuid.NewString(), State: "ready", Payload: json.RawMessage(`{"schema_version":1,"state":"ready","redacted":true}`)}
	}
	host, err := NewTriageHost(f.service, TriagePorts{
		Input: func(context.Context, RoleBinding) (TriageInputInfo, error) { return backend.info, nil },
		Detail: func(_ context.Context, _ RoleBinding, finding string) (TriageFindingDetail, error) {
			backend.detailReads++
			return backend.details[finding], nil
		},
		Evidence: func(_ context.Context, _ RoleBinding, finding string) (TriageFindingEvidence, error) {
			backend.evidenceReads++
			return backend.evidence[finding], nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return f, binding, host, backend
}

func triageCandidate(t *testing.T, backend *triageBackend) *contract.RoleResult {
	t.Helper()
	data := roles.TriageData{FindingRefs: append([]string{}, backend.info.FindingRefs...), EvidenceRefs: []string{}, AttemptRefs: []string{}, Assessments: []roles.Assessment{}}
	for _, finding := range backend.info.FindingRefs {
		ref := backend.evidence[finding].EvidenceRef
		data.EvidenceRefs = append(data.EvidenceRefs, ref)
		data.Assessments = append(data.Assessments, roles.Assessment{FindingRef: finding, EvidenceRefs: []string{ref}, Interpretation: "A recorded server error warrants manual investigation; no new reproduction was performed."})
	}
	return &contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Selected evidence reviewed", Data: factoryJSON(t, data), Limitations: []string{}, Questions: []string{}}
}

func TestTriageHostOnlyReadsSelectedEvidence(t *testing.T) {
	f, binding, host, backend := triageFixture(t)
	ctx := context.Background()
	view, _ := f.service.Get(ctx, f.id)
	input, err := host.Prepare(ctx, RolePreparation{Task: view.Document.Task, Plan: view.Document.Plans[0], Step: f.steps[0]})
	if err != nil || len(input.Sources) != 1 {
		t.Fatal(input, err)
	}
	bound, err := host.Tools(ctx, binding)
	if err != nil || len(bound) != 3 {
		t.Fatal(bound, err)
	}
	want := []string{"list_findings", "get_finding_detail", "get_finding_evidence"}
	for i, tool := range bound {
		if tool.Name() != want[i] || tool.(*fuzzerTool).ToolGroup != tools.GroupRemoteRead {
			t.Fatal("unexpected tool or effect capability", tool.Name())
		}
	}
	listed, err := bound[0].Execute(ctx, []byte(`{"limit":1}`))
	if err != nil || !strings.Contains(listed.Content, `"next_offset":1`) || !strings.Contains(listed.Content, `"more":true`) || strings.Contains(listed.Content, backend.info.FindingRefs[1]) {
		t.Fatal(listed, err)
	}
	for i := 1; i < len(bound); i++ {
		value, err := bound[i].Execute(ctx, factoryJSON(t, map[string]string{"finding_ref": backend.info.FindingRefs[0]}))
		if err != nil || len(value.Content) > 32<<10 {
			t.Fatal(value, err)
		}
		before := backend.detailReads + backend.evidenceReads
		if _, err = bound[i].Execute(ctx, factoryJSON(t, map[string]string{"finding_ref": uuid.NewString()})); !errors.Is(err, contract.ErrPermission) || backend.detailReads+backend.evidenceReads != before {
			t.Fatal("foreign finding reached adapter", err)
		}
		for _, raw := range []string{`{}`, `{"finding_ref":null}`, `{"finding_ref":"` + backend.info.FindingRefs[0] + `","finding_ref":"` + backend.info.FindingRefs[0] + `"}`, `{"finding_ref":"` + backend.info.FindingRefs[0] + `","url":"http://foreign.test"}`} {
			if _, err = bound[i].Execute(ctx, []byte(raw)); !errors.Is(err, contract.ErrInvalid) || backend.detailReads+backend.evidenceReads != before {
				t.Fatal("invalid request reached adapter", raw, err)
			}
		}
	}
	if err := host.ValidateResult(ctx, binding, triageCandidate(t, backend)); err != nil {
		t.Fatal(err)
	}
	if err := host.Cleanup(ctx, binding); err != nil {
		t.Fatal(err)
	}
	after, _ := f.service.Get(ctx, f.id)
	if len(after.Document.Actions) != 0 || len(after.Document.Resources) != 0 || after.Document.Task.Usage.TargetAttempts != 0 {
		t.Fatal("read-only triage created external work")
	}
}

func TestTriageHostRejectsInventedAndIncompleteConclusions(t *testing.T) {
	for _, mode := range []string{"foreign_finding", "foreign_evidence", "cross_finding_evidence", "duplicate_assessment", "missing_assessment", "missing_finding", "missing_evidence", "active_attempt", "truncated", "insufficient", "unavailable", "foreign_run", "wrong_finding", "oversized_payload", "foreign_binding"} {
		t.Run(mode, func(t *testing.T) {
			_, binding, host, backend := triageFixture(t)
			result := triageCandidate(t, backend)
			decoded, _ := roles.DecodeData("triage", result.Data)
			data := decoded.(*roles.TriageData)
			finding := data.FindingRefs[0]
			evidence := backend.evidence[finding]
			switch mode {
			case "foreign_finding":
				data.FindingRefs[0] = uuid.NewString()
			case "foreign_evidence":
				data.EvidenceRefs[0] = uuid.NewString()
			case "cross_finding_evidence":
				data.Assessments[0].EvidenceRefs[0] = data.EvidenceRefs[1]
			case "duplicate_assessment":
				data.Assessments = append(data.Assessments, data.Assessments[0])
			case "missing_assessment":
				data.Assessments = data.Assessments[:1]
			case "missing_finding":
				data.FindingRefs = data.FindingRefs[:1]
			case "missing_evidence":
				data.Assessments[0].EvidenceRefs = []string{}
			case "active_attempt":
				data.AttemptRefs = []string{uuid.NewString()}
			case "truncated":
				backend.info.Truncated = true
			case "insufficient":
				evidence.State = "insufficient_evidence"
			case "unavailable":
				evidence.State = "unavailable"
			case "foreign_run":
				evidence.RunRefs = []string{uuid.NewString()}
			case "wrong_finding":
				evidence.FindingRef = data.FindingRefs[1]
			case "oversized_payload":
				evidence.Payload = factoryJSON(t, map[string]string{"oversized": strings.Repeat("x", 24<<10)})
			case "foreign_binding":
				binding.DelegationID = uuid.NewString()
			}
			backend.evidence[finding] = evidence
			result.Data = factoryJSON(t, data)
			if err := host.ValidateResult(context.Background(), binding, result); err == nil {
				t.Fatal("unsupported completion accepted", mode)
			}
		})
	}
}

func TestTriageHostSupportsPartialAndZeroFindings(t *testing.T) {
	_, binding, host, backend := triageFixture(t)
	result := triageCandidate(t, backend)
	evidence := backend.evidence[backend.info.FindingRefs[0]]
	evidence.State = "unavailable"
	backend.evidence[evidence.FindingRef] = evidence
	backend.info.Truncated = true
	result.Outcome, result.Limitations = "partial", []string{"One evidence source is unavailable and the selected inventory was bounded."}
	if err := host.ValidateResult(context.Background(), binding, result); err != nil {
		t.Fatal("explicit partial result rejected", err)
	}
	backend.info.FindingRefs, backend.info.Truncated = []string{}, false
	result = triageCandidate(t, backend)
	if err := host.ValidateResult(context.Background(), binding, result); err != nil {
		t.Fatal("valid zero-findings result rejected", err)
	}
}

func TestTriageEmptySelectionExposesOnlyItsTruthfulList(t *testing.T) {
	for _, truncated := range []bool{false, true} {
		_, binding, host, backend := triageFixture(t)
		backend.info.FindingRefs = []string{}
		backend.info.Truncated = truncated
		host.attempts = &AttemptHost{}
		tools, err := host.Tools(context.Background(), binding)
		if err != nil || len(tools) != 1 || tools[0].Name() != "list_findings" {
			t.Fatal("empty selection advertised finding or attempt actions", err)
		}
		result, err := tools[0].Execute(context.Background(), json.RawMessage(`{}`))
		var page struct {
			FindingRefs []string `json:"finding_refs"`
			Truncated   bool     `json:"truncated"`
		}
		if err != nil || result.IsError || json.Unmarshal([]byte(result.Content), &page) != nil || page.FindingRefs == nil || len(page.FindingRefs) != 0 || page.Truncated != truncated || backend.detailReads != 0 || backend.evidenceReads != 0 {
			t.Fatal("empty or truncated selection facts were rewritten", err)
		}
	}
}

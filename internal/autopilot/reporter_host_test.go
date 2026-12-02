package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
	"github.com/v0lka/sp4rk/agent"
	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/tools"
)

type reporterNativeCaller struct{ factoryCaller }

func (c reporterNativeCaller) WithStructuredFinish() agent.LLMCaller { return c }

func reporterNativeFinish(t *testing.T, candidate *contract.RoleResult) *spark.ChatResponse {
	t.Helper()
	return &spark.ChatResponse{Model: "fixture", StopReason: "tool_use", Message: spark.Message{Role: "assistant", ToolCalls: []spark.ToolCall{{ID: uuid.NewString(), Name: "finish", Input: factoryJSON(t, candidate)}}}}
}

func reporterFixture(t *testing.T, findingCount int, mutations ...func(*contract.ReportSource)) (fixture, RoleBinding, *ReporterHost, contract.ReportSource) {
	t.Helper()
	f := foundation(t, false, 1)
	f.steps[0].Role = "reporter"
	f.constraints = addPolicy(t, f, strings.Replace(fixturePolicy, `"recon":["inspect_inputs"]`, `"reporter":["get_task_report_input","get_step_result","get_finding_detail","get_finding_evidence"]`, 1))
	sourceID := uuid.NewString()
	f.steps[0].Input = factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "snapshot", ID: sourceID}}})
	// A trusted legacy plan permits arranging the source after Start. Reporter
	// preparation still validates the complete source and exact accepted input.
	if _, err := f.service.PutPlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	// These host tests arrange a frozen source directly rather than exercising
	// capture/orchestration. Mark the already typed fixture plan as version 1 so
	// ResolveStepInput applies the same source checks as a production plan.
	f.store.mu.Lock()
	prepared := f.store.docs[f.id]
	prepared.Document.Plans[0].InputVersion = 1
	f.store.docs[f.id] = prepared
	f.store.mu.Unlock()
	view, _ := f.service.Get(context.Background(), f.id)
	policy, err := f.service.GetSnapshot(context.Background(), f.id, f.constraints)
	if err != nil {
		t.Fatal(err)
	}
	source := contract.ReportSource{SchemaVersion: 1, Kind: "task_report_source", TaskID: f.id, SourceRef: sourceID, Revision: view.Document.Task.Revision, FactsSHA256: reportFactsSHA(view.Document), Goal: view.Document.Task.Goal, GoalVersion: view.Document.Task.GoalVersion, GoalHistory: []contract.GoalRevision{}, PlanVersion: 1, State: contract.Running, Inputs: []contract.ReportIdentity{}, Constraints: []contract.ReportIdentity{{Ref: f.constraints, Kind: "constraints", SHA256: policy.SHA256, Available: true, Policy: policy.Content}}, ApprovedConstraintsRef: f.constraints, Limits: view.Document.Task.Limits, Usage: view.Document.Task.Usage, Steps: []contract.ReportStep{}, Runs: []contract.ReportRun{}, Findings: []contract.ReportFinding{}, Attempts: []contract.ReportAttempt{}, Gaps: []string{}, ManifestComplete: true, CountsExact: true}
	for _, step := range view.Document.Steps {
		source.Steps = append(source.Steps, contract.ReportStep{Ref: step.ID, Role: step.Role, Status: step.Status, Required: step.Required})
	}
	if findingCount > 0 {
		run := uuid.NewString()
		source.Runs = append(source.Runs, contract.ReportRun{CampaignRef: uuid.NewString(), RunRef: run, Status: "FINISHED", StatisticsAvailable: true, TestsTotal: 42, RawFindings: int64(findingCount + 3)})
		for range findingCount {
			source.Findings = append(source.Findings, contract.ReportFinding{FindingRef: uuid.NewString(), RunRefs: []string{run}, Type: "SERVER_ERROR", Status: "CONFIRMED", Severity: "HIGH", EvidenceRef: uuid.NewString(), EvidenceState: "ready", Evidence: json.RawMessage(`{"schema_version":3,"state":"ready","samples":[],"limitations":[]}`)})
		}
		sort.Slice(source.Findings, func(i, j int) bool { return source.Findings[i].FindingRef < source.Findings[j].FindingRef })
		source.UniqueFindings, source.FindingRunAssociations, source.RawFindings = findingCount, findingCount, int64(findingCount+3)
	}
	for _, mutate := range mutations {
		mutate(&source)
	}
	reporterSaveSource(t, f, source)
	input := roles.Input{SchemaVersion: 1, TaskID: f.id, StepID: f.steps[0].ID, RoleID: "reporter", PlanVersion: 1, Objective: f.steps[0].Objective, ConstraintsRef: f.constraints, Input: roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: sourceID}}}}
	raw := factoryJSON(t, input)
	d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("delegate"), StepID: f.steps[0].ID, PlanVersion: 1, Execution: &contract.DelegationExecution{ClaimID: uuid.NewString(), RoleID: "reporter", BackendID: "local", ModelIdentity: "openai/fixture", ProfileSHA256: strings.Repeat("a", 64), InputSHA256: fuzzerDigest(raw), Input: raw}})
	if err != nil {
		t.Fatal(err)
	}
	host, err := NewReporterHost(f.service)
	if err != nil {
		t.Fatal(err)
	}
	return f, RoleBinding{TaskID: f.id, DelegationID: d.EntityID, StepID: f.steps[0].ID, RoleID: "reporter", PlanVersion: 1, Input: input}, host, source
}

func reporterSaveSource(t *testing.T, f fixture, source contract.ReportSource) {
	t.Helper()
	if err := f.service.PutSnapshot(context.Background(), contract.Snapshot{ID: source.SourceRef, TaskID: f.id, Kind: "report", Content: factoryJSON(t, source), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
}

func reporterAddSavedAttempts(source *contract.ReportSource) {
	otherRun := contract.ReportRun{CampaignRef: source.Runs[0].CampaignRef, RunRef: uuid.NewString(), Status: "FINISHED", StatisticsAvailable: true, TestsTotal: 99}
	source.Runs = append(source.Runs, otherRun)
	source.Findings[1].RunRefs = []string{otherRun.RunRef}
	for i := range 3 {
		finding := source.Findings[0]
		if i == 2 {
			finding = source.Findings[1]
		}
		result := contract.AttemptResult{Verdict: "reproduced", CompletionReason: "completed", Runs: 3, CompletedRuns: 3, MatchedRuns: 3, HealthyControls: 6}
		if i == 1 {
			result.Verdict, result.MatchedRuns = "not_reproduced", 0
		}
		source.Attempts = append(source.Attempts, contract.ReportAttempt{Ref: uuid.NewString(), StepRef: uuid.NewString(), DelegationRef: uuid.NewString(), FindingRef: finding.FindingRef, RunRef: finding.RunRefs[0], EvidenceRef: uuid.NewString(), SourceSnapshot: contract.ReportIdentity{Ref: uuid.NewString(), Kind: "triage_evidence", SHA256: strings.Repeat("c", 64), Available: true, Policy: json.RawMessage(`{"claim_id":"private-claim","request_key":"private-key","artifact_path":"private-artifact","input":"PRIVATE_INPUT_BYTES"}`)}, State: contract.AttemptCompleted, Result: result})
	}
}

func reporterCandidate(t *testing.T, source contract.ReportSource) *contract.RoleResult {
	t.Helper()
	data := roles.ReporterData{PriorityFindingIDs: []string{}, Recommendations: []roles.Recommendation{}}
	if len(source.Findings) > 0 {
		id := source.Findings[len(source.Findings)-1].FindingRef
		data.PriorityFindingIDs = append(data.PriorityFindingIDs, id)
		data.Recommendations = append(data.Recommendations, roles.Recommendation{FindingID: id, Category: "manual_review", Comment: "Review the saved server error evidence."})
	}
	return &contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Priorities reference the saved evidence", Data: factoryJSON(t, data), Limitations: []string{}, Questions: []string{}}
}

func reporterTools(t *testing.T, host *ReporterHost, binding RoleBinding) map[string]tools.Tool {
	t.Helper()
	bound, err := host.Tools(context.Background(), binding)
	if err != nil {
		t.Fatal(bound, err)
	}
	result := map[string]tools.Tool{}
	for _, tool := range bound {
		if tool.(*fuzzerTool).ToolGroup != tools.GroupRemoteRead {
			t.Fatal("Reporter exposed an effect capability", tool.Name())
		}
		result[tool.Name()] = tool
	}
	return result
}

func TestReporterHostSnapshotPagesDetailsAndZeroFindings(t *testing.T) {
	for _, count := range []int{0, 3} {
		t.Run(string(rune('0'+count)), func(t *testing.T) {
			f, binding, host, source := reporterFixture(t, count)
			ctx := context.Background()
			view, _ := f.service.Get(ctx, f.id)
			input, err := host.Prepare(ctx, RolePreparation{Task: view.Document.Task, Plan: view.Document.Plans[0], Step: f.steps[0]})
			if err != nil || !reflect.DeepEqual(input, binding.Input.Input) {
				t.Fatal(input, err)
			}
			bound := reporterTools(t, host, binding)
			wantNames := []string{"get_task_report_input", "get_step_result"}
			if count > 0 {
				wantNames = append(wantNames, "get_finding_detail", "get_finding_evidence")
			}
			if len(bound) != len(wantNames) {
				t.Fatal("catalog did not follow captured finding membership", bound)
			}
			for _, name := range wantNames {
				if bound[name] == nil {
					t.Fatal("missing snapshot read", name)
				}
			}
			page, err := bound["get_task_report_input"].Execute(ctx, []byte(`{"limit":1}`))
			if err != nil || len(page.Content) > 32<<10 || strings.Contains(page.Content, `"evidence":`) {
				t.Fatal(page, err)
			}
			var projection struct {
				Summary struct {
					State            contract.State `json:"state"`
					PlanVersion      int64          `json:"plan_version"`
					ManifestComplete bool           `json:"manifest_complete"`
					CountsExact      bool           `json:"counts_exact"`
					UniqueFindings   int            `json:"unique_findings"`
				} `json:"summary"`
			}
			if json.Unmarshal([]byte(page.Content), &projection) != nil || projection.Summary.State != contract.Running || projection.Summary.PlanVersion != source.PlanVersion || !projection.Summary.ManifestComplete || !projection.Summary.CountsExact || projection.Summary.UniqueFindings != count {
				t.Fatal("report input rewrote capture facts into a readiness decision", page)
			}
			if count > 0 {
				if !strings.Contains(page.Content, `"next_offset":1`) || !strings.Contains(page.Content, `"more":true`) || strings.Contains(page.Content, source.Findings[1].FindingRef) {
					t.Fatal("page did not preserve saved membership", page)
				}
				for _, name := range []string{"get_finding_detail", "get_finding_evidence"} {
					value, err := bound[name].Execute(ctx, factoryJSON(t, map[string]string{"finding_ref": source.Findings[0].FindingRef}))
					if err != nil || !strings.Contains(value.Content, source.Findings[0].EvidenceRef) || len(value.Content) > 32<<10 {
						t.Fatal(name, value, err)
					}
					if name == "get_finding_detail" && strings.Contains(value.Content, `"evidence":`) {
						t.Fatal("detail included saved payload", value)
					}
				}
			}
			step, err := bound["get_step_result"].Execute(ctx, factoryJSON(t, map[string]string{"step_id": f.steps[0].ID}))
			if err != nil || !strings.Contains(step.Content, `"status":"pending"`) {
				t.Fatal("read substituted current running step for frozen pending fact", step, err)
			}
			if err := host.ValidateResult(ctx, binding, reporterCandidate(t, source)); err != nil {
				t.Fatal(err)
			}
			if err := host.Cleanup(ctx, binding); err != nil {
				t.Fatal(err)
			}
			after, _ := f.service.Get(ctx, f.id)
			if len(after.Document.Actions) != 0 || len(after.Document.Resources) != 0 || after.Document.Task.Usage.TargetAttempts != 0 || after.Document.Task.ReportRef != "" {
				t.Fatal("Reporter performed target work or finalized task")
			}
		})
	}
}

func TestReporterHostEmptyIncompleteManifestRetainsCountsAndGaps(t *testing.T) {
	_, binding, host, source := reporterFixture(t, 0, func(source *contract.ReportSource) {
		source.ManifestComplete, source.CountsExact = false, false
		source.UniqueFindings = contract.MaxReportFindings + 1
		source.RawFindings = 20000
		source.Gaps = []string{"finding_manifest_limit"}
		source.BlockingGaps = []string{"finding_manifest_limit"}
	})
	bound := reporterTools(t, host, binding)
	if len(bound) != 2 || bound["get_finding_detail"] != nil || bound["get_finding_evidence"] != nil {
		t.Fatal("empty incomplete manifest exposed finding references", bound)
	}
	page, err := bound["get_task_report_input"].Execute(context.Background(), []byte(`{}`))
	var projection struct {
		Summary  reporterSummary         `json:"summary"`
		Findings []reporterFindingDetail `json:"findings"`
	}
	if err != nil || json.Unmarshal([]byte(page.Content), &projection) != nil || len(projection.Findings) != 0 || projection.Summary.ManifestComplete || projection.Summary.CountsExact || projection.Summary.UniqueFindings != source.UniqueFindings || projection.Summary.RawFindings != source.RawFindings || !reflect.DeepEqual(projection.Summary.Gaps, source.Gaps) || !reflect.DeepEqual(projection.Summary.BlockingGaps, source.BlockingGaps) {
		t.Fatal("empty reference domain rewrote incomplete capture facts", page, err)
	}
	if bound["get_step_result"] == nil {
		t.Fatal("empty manifest removed captured step access")
	}
}

func TestReporterHostRejectsMalformedToolArgumentsAndForeignReferences(t *testing.T) {
	f, binding, host, source := reporterFixture(t, 2)
	bound := reporterTools(t, host, binding)
	for name, cases := range map[string][]string{
		"get_task_report_input": {`null`, `{"offset":null}`, `{"offset":-1}`, `{"offset":10001}`, `{"limit":0}`, `{"limit":51}`, `{"limit":1,"limit":2}`, `{"url":"http://private.invalid"}`},
		"get_step_result":       {`{}`, `{"step_id":null}`, `{"step_id":"invalid"}`, `{"step_id":"` + f.steps[0].ID + `","step_id":"` + f.steps[0].ID + `"}`, `{"step_id":"` + f.steps[0].ID + `","extra":true}`},
		"get_finding_detail":    {`{}`, `{"finding_ref":null}`, `{"finding_ref":"invalid"}`, `{"finding_ref":"` + source.Findings[0].FindingRef + `","finding_ref":"` + source.Findings[0].FindingRef + `"}`},
		"get_finding_evidence":  {`{}`, `{"finding_ref":null}`, `{"finding_ref":"invalid"}`, `{"finding_ref":"` + source.Findings[0].FindingRef + `","path":"private"}`},
	} {
		for _, raw := range cases {
			if _, err := bound[name].Execute(context.Background(), []byte(raw)); !errors.Is(err, contract.ErrInvalid) {
				t.Fatal(name, raw, err)
			}
		}
	}
	for _, name := range []string{"get_step_result", "get_finding_detail", "get_finding_evidence"} {
		field := "finding_ref"
		if name == "get_step_result" {
			field = "step_id"
		}
		if _, err := bound[name].Execute(context.Background(), factoryJSON(t, map[string]string{field: uuid.NewString()})); !errors.Is(err, contract.ErrPermission) {
			t.Fatal("foreign snapshot reference accepted", name, err)
		}
	}
}

func TestReporterHostChecksBindingEveryInvocationAndUsesFrozenFacts(t *testing.T) {
	for _, mutation := range []string{"delegation", "step", "role", "plan", "input", "digest", "epoch", "revoked", "stop"} {
		t.Run(mutation, func(t *testing.T) {
			f, binding, host, _ := reporterFixture(t, 1)
			bound := reporterTools(t, host, binding)
			switch mutation {
			case "delegation":
				binding.DelegationID = uuid.NewString()
			case "step":
				binding.StepID = uuid.NewString()
			case "role":
				binding.RoleID = "triage"
			case "plan":
				binding.PlanVersion++
			case "input":
				binding.Input.Input.Sources[0].ID = uuid.NewString()
			case "revoked":
				revoked := addPolicy(t, f, strings.Replace(fixturePolicy, `"recon":["inspect_inputs"]`, `"reporter":[]`, 1))
				f.store.mu.Lock()
				view := f.store.docs[f.id]
				view.Document.Task.ApprovedConstraintsRef = revoked
				f.store.docs[f.id] = view
				f.store.mu.Unlock()
			case "stop":
				if _, err := f.service.Stop(context.Background(), f.cmd("stop")); err != nil {
					t.Fatal(err)
				}
			default:
				f.store.mu.Lock()
				view := f.store.docs[f.id]
				d := view.Document.Delegations[binding.DelegationID]
				if mutation == "digest" {
					d.Execution.InputSHA256 = strings.Repeat("f", 64)
				} else {
					d.Epoch = uuid.NewString()
				}
				view.Document.Delegations[d.ID] = d
				f.store.docs[f.id] = view
				f.store.mu.Unlock()
			}
			if mutation == "revoked" || mutation == "stop" || mutation == "digest" || mutation == "epoch" {
				if _, err := bound["get_task_report_input"].Execute(context.Background(), []byte(`{}`)); !errors.Is(err, contract.ErrPermission) {
					t.Fatal("tool ignored changed authority", err)
				}
			} else if _, err := host.Tools(context.Background(), binding); !errors.Is(err, contract.ErrPermission) {
				t.Fatal("forged binding accepted", err)
			}
		})
	}
}

func TestReporterHostResultRecommendationsRemainSnapshotSubsets(t *testing.T) {
	for _, mode := range []string{"invented_priority", "invented_recommendation", "category", "formal_edit", "partial"} {
		t.Run(mode, func(t *testing.T) {
			_, binding, host, source := reporterFixture(t, 2)
			candidate := reporterCandidate(t, source)
			decoded, _ := roles.DecodeData("reporter", candidate.Data)
			data := decoded.(*roles.ReporterData)
			switch mode {
			case "invented_priority":
				data.PriorityFindingIDs[0] = uuid.NewString()
			case "invented_recommendation":
				data.Recommendations[0].FindingID = uuid.NewString()
			case "category":
				data.Recommendations[0].Category = "change_severity"
			case "formal_edit":
				candidate.Data = json.RawMessage(`{"priority_finding_ids":[],"recommendations":[],"severity":"CRITICAL"}`)
			case "partial":
				candidate.Outcome, candidate.Limitations = "partial", []string{"Saved evidence needs manual review."}
			}
			if mode != "formal_edit" {
				candidate.Data = factoryJSON(t, data)
			}
			err := host.ValidateResult(context.Background(), binding, candidate)
			if mode == "partial" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, contract.ErrRoleResult) {
				t.Fatal("ungrounded model data accepted", err)
			}
		})
	}
}

func TestReporterHostBoundsLargePagesWithoutOmittingTheManifest(t *testing.T) {
	_, binding, host, source := reporterFixture(t, 50, func(source *contract.ReportSource) {
		for len(source.Runs) < 12 {
			source.Runs = append(source.Runs, contract.ReportRun{CampaignRef: uuid.NewString(), RunRef: uuid.NewString(), Status: "FINISHED", StatisticsAvailable: true})
		}
		runRefs := []string{}
		for _, run := range source.Runs {
			runRefs = append(runRefs, run.RunRef)
		}
		sort.Strings(runRefs)
		for i := range source.Findings {
			source.Findings[i].RunRefs = append([]string{}, runRefs...)
		}
		source.FindingRunAssociations = len(source.Findings) * len(runRefs)
	})
	bound := reporterTools(t, host, binding)
	if _, err := bound["get_task_report_input"].Execute(context.Background(), []byte(`{"limit":50}`)); !errors.Is(err, contract.ErrLimit) {
		t.Fatal("oversized page did not return an explicit limit error", err)
	}
	seen := []string{}
	for offset := 0; offset < len(source.Findings); offset += 5 {
		value, err := bound["get_task_report_input"].Execute(context.Background(), factoryJSON(t, map[string]int{"offset": offset, "limit": 5}))
		if err != nil || len(value.Content) > 32<<10 {
			t.Fatal(value, err)
		}
		var page struct {
			Findings []reporterFindingDetail `json:"findings"`
		}
		if err := json.Unmarshal([]byte(value.Content), &page); err != nil {
			t.Fatal(err)
		}
		for _, finding := range page.Findings {
			seen = append(seen, finding.FindingRef)
		}
	}
	if len(seen) != len(source.Findings) {
		t.Fatal("bounded pages lost source members", len(seen), len(source.Findings))
	}
	for i, ref := range seen {
		if source.Findings[i].FindingRef != ref {
			t.Fatal("manifest order changed across pages")
		}
	}
}

func TestReporterHostNeverRefreshesAcceptedSnapshotFromLiveTask(t *testing.T) {
	f, binding, host, source := reporterFixture(t, 1)
	bound := reporterTools(t, host, binding)
	f.store.mu.Lock()
	view := f.store.docs[f.id]
	view.Document.Task.Goal = "A later live goal must not replace the report source"
	view.Document.Task.GoalVersion++
	f.store.docs[f.id] = view
	f.store.mu.Unlock()
	value, err := bound["get_task_report_input"].Execute(context.Background(), []byte(`{}`))
	if err != nil || !strings.Contains(value.Content, source.Goal) || strings.Contains(value.Content, view.Document.Task.Goal) {
		t.Fatal("accepted source was refreshed from live data", value, err)
	}
	if _, err := host.Prepare(context.Background(), RolePreparation{Task: view.Document.Task, Step: f.steps[0], Plan: view.Document.Plans[0]}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("new preparation accepted stale source facts", err)
	}
}

func TestReporterHostFindingDetailPagesSavedAttemptVerdictsAndExactRuns(t *testing.T) {
	f, binding, host, source := reporterFixture(t, 2, reporterAddSavedAttempts)
	bound := reporterTools(t, host, binding)
	finding := source.Findings[0]
	// The report's original saved result remains separate from the live task's
	// current counters, including when no executable attempt adapter exists.
	f.store.mu.Lock()
	view := f.store.docs[f.id]
	view.Document.Task.Usage.TargetAttempts = 999
	f.store.docs[f.id] = view
	f.store.mu.Unlock()
	for offset := range 2 {
		value, err := bound["get_finding_detail"].Execute(context.Background(), factoryJSON(t, map[string]any{"finding_ref": finding.FindingRef, "attempt_offset": offset, "attempt_limit": 1}))
		if err != nil || len(value.Content) > 32<<10 {
			t.Fatal(value, err)
		}
		var detail reporterFindingView
		if err := json.Unmarshal([]byte(value.Content), &detail); err != nil {
			t.Fatal(err)
		}
		if detail.FindingRef != finding.FindingRef || detail.AttemptOffset != offset || detail.NextAttemptOffset != offset+1 || detail.MoreAttempts != (offset == 0) || detail.AttemptTotal != 2 || len(detail.Attempts) != 1 || !reflect.DeepEqual(detail.Runs, source.Runs[:1]) {
			t.Fatal("detail substituted or omitted saved facts", detail)
		}
		want := source.Attempts[offset]
		want.SourceSnapshot.Policy = nil
		if !reflect.DeepEqual(detail.Attempts[0], want) {
			t.Fatal("attempt verdict was changed or another finding leaked", detail.Attempts[0], want)
		}
		for _, private := range []string{"PRIVATE_INPUT_BYTES", "private-claim", "private-key", "private-artifact", `"claim_id"`, `"request_key"`, `"artifact_path"`} {
			if strings.Contains(value.Content, private) {
				t.Fatal("detail exposed private authority or input", private)
			}
		}
	}
	for _, raw := range []string{
		`{"finding_ref":"` + finding.FindingRef + `","attempt_offset":-1}`,
		`{"finding_ref":"` + finding.FindingRef + `","attempt_offset":33}`,
		`{"finding_ref":"` + finding.FindingRef + `","attempt_limit":0}`,
		`{"finding_ref":"` + finding.FindingRef + `","attempt_limit":5}`,
		`{"finding_ref":"` + finding.FindingRef + `","attempt_limit":null}`,
		`{"finding_ref":"` + finding.FindingRef + `","attempt_limit":1,"attempt_limit":2}`,
	} {
		if _, err := bound["get_finding_detail"].Execute(context.Background(), []byte(raw)); !errors.Is(err, contract.ErrInvalid) {
			t.Fatal("invalid attempt page accepted", raw, err)
		}
	}
	if _, err := bound["get_finding_evidence"].Execute(context.Background(), factoryJSON(t, map[string]any{"finding_ref": finding.FindingRef, "attempt_limit": 1})); !errors.Is(err, contract.ErrInvalid) {
		t.Fatal("evidence tool silently accepted detail-only paging arguments", err)
	}
}

func TestReporterHostNativeSDKReadsOnlyAuthorizedSnapshotTools(t *testing.T) {
	f, binding, host, source := reporterFixture(t, 2, reporterAddSavedAttempts)
	bound, err := host.Tools(context.Background(), binding)
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := roles.LoadProfiles()
	if err != nil {
		t.Fatal(err)
	}
	candidate := reporterCandidate(t, source)
	names := []string{"get_task_report_input", "get_step_result", "get_finding_detail", "get_finding_evidence"}
	args := []json.RawMessage{json.RawMessage(`{"limit":1}`), factoryJSON(t, map[string]string{"step_id": f.steps[0].ID}), factoryJSON(t, map[string]string{"finding_ref": source.Findings[0].FindingRef}), factoryJSON(t, map[string]string{"finding_ref": source.Findings[0].FindingRef})}
	calls := 0
	result, err := roles.Run(context.Background(), roles.RunRequest{Profile: profiles["reporter"], Input: factoryJSON(t, binding.Input), ModelIdentity: "openai/fixture", ContextTokens: 32768, OutputTokens: 2048, Tools: bound, Authorize: func(ctx context.Context, name string) error {
		return f.service.AuthorizeTool(ctx, f.id, binding.DelegationID, name)
	}, Caller: reporterNativeCaller{factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		calls++
		if len(request.Tools) != 5 {
			t.Errorf("unexpected native tool descriptors: %d", len(request.Tools))
		}
		if calls > 1 {
			last := request.Messages[len(request.Messages)-1]
			if last.Role != "tool" || !strings.Contains(last.Content, "<untrusted-content") {
				t.Error("saved evidence lost native untrusted boundary")
			}
			if calls == 4 && (!strings.Contains(last.Content, `"verdict":"reproduced"`) || !strings.Contains(last.Content, `"tests_total":42`)) {
				t.Error("native Reporter did not receive saved attempt verdict and exact run counters")
			}
		}
		if calls > len(names) {
			return reporterNativeFinish(t, candidate), nil
		}
		return &spark.ChatResponse{Model: "fixture", StopReason: "tool_use", Message: spark.Message{Role: "assistant", ToolCalls: []spark.ToolCall{{ID: uuid.NewString(), Name: names[calls-1], Input: args[calls-1]}}}}, nil
	})}})
	if err != nil || result == nil || calls != 5 {
		t.Fatal(result, err, calls)
	}
	if err := host.ValidateResult(context.Background(), binding, result); err != nil {
		t.Fatal(err)
	}
}

func TestReporterHostNativeSDKEmptyManifestCatalogAndFinish(t *testing.T) {
	for _, mode := range []string{"complete", "incomplete", "unavailable_finding_read"} {
		t.Run(mode, func(t *testing.T) {
			f, binding, host, source := reporterFixture(t, 0, func(source *contract.ReportSource) {
				if mode == "incomplete" {
					source.ManifestComplete, source.CountsExact = false, false
					source.UniqueFindings = contract.MaxReportFindings + 1
					source.Gaps = []string{"finding_manifest_limit"}
				}
			})
			bound, err := host.Tools(context.Background(), binding)
			if err != nil {
				t.Fatal(err)
			}
			profiles, err := roles.LoadProfiles()
			if err != nil {
				t.Fatal(err)
			}
			candidate := reporterCandidate(t, source)
			if mode == "incomplete" {
				candidate.Outcome = "partial"
				candidate.Limitations = []string{"The captured finding manifest exceeds its limit; finding counts are incomplete."}
			}
			calls := 0
			result, err := roles.Run(context.Background(), roles.RunRequest{Profile: profiles["reporter"], Input: factoryJSON(t, binding.Input), ModelIdentity: "openai/fixture", ContextTokens: 32768, OutputTokens: 2048, Tools: bound, Authorize: func(ctx context.Context, name string) error {
				return f.service.AuthorizeTool(ctx, f.id, binding.DelegationID, name)
			}, Caller: reporterNativeCaller{factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				want := map[string]bool{"get_task_report_input": true, "get_step_result": true, "finish": true}
				for _, tool := range request.Tools {
					if !want[tool.Name] {
						t.Errorf("empty source exposed unexpected native descriptor %s", tool.Name)
					}
					delete(want, tool.Name)
				}
				if len(want) != 0 || len(request.Tools) != 3 {
					t.Error("empty source lost base reads or native finish", want)
				}
				if calls == 2 {
					last := request.Messages[len(request.Messages)-1]
					if last.Role != "tool" || !strings.Contains(last.Content, "<untrusted-content") || !strings.Contains(last.Content, `"findings":[]`) {
						t.Error("empty source lost its native untrusted read boundary")
					}
					if mode == "incomplete" && (!strings.Contains(last.Content, `"manifest_complete":false`) || !strings.Contains(last.Content, `"counts_exact":false`) || !strings.Contains(last.Content, "finding_manifest_limit")) {
						t.Error("native empty source hid its incomplete manifest")
					}
				}
				name, input := "get_task_report_input", json.RawMessage(`{}`)
				if calls == 2 {
					name, input = "get_step_result", factoryJSON(t, map[string]string{"step_id": f.steps[0].ID})
				}
				if calls == 3 {
					if mode != "unavailable_finding_read" {
						return reporterNativeFinish(t, candidate), nil
					}
					name, input = "get_finding_detail", factoryJSON(t, map[string]string{"finding_ref": uuid.NewString()})
				}
				return &spark.ChatResponse{Model: "fixture", StopReason: "tool_use", Message: spark.Message{Role: "assistant", ToolCalls: []spark.ToolCall{{ID: uuid.NewString(), Name: name, Input: input}}}}, nil
			})}})
			if mode == "unavailable_finding_read" {
				if err == nil || result != nil || calls != 3 {
					t.Fatal("native caller accepted an omitted finding tool", result, err, calls)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(result, candidate) || calls != 3 {
				t.Fatal("reduced native catalog changed the supplied finish outcome", result, candidate, err, calls)
			}
			if err := host.ValidateResult(context.Background(), binding, result); err != nil {
				t.Fatal(err)
			}
		})
	}
}

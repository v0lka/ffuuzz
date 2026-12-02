package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/recon"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
)

const autopilotMissingClassification = "The selected recording has no approved execution classification."

// An unclassified saved recording is legitimate read-only input. The finished
// product must retain its missing classification through Recon and reporting,
// even when Reporter completes its own grounded advisory work successfully.
func TestLiveBuiltProductAutopilotMissingInputs(t *testing.T) {
	dsn, binary := os.Getenv("FFUUZZ_PRODUCT_TEST_DSN"), os.Getenv("FFUUZZ_SMOKE_BINARY")
	if dsn == "" || binary == "" {
		if os.Getenv("FFUUZZ_REQUIRE_PRODUCT_TESTS") == "1" {
			t.Fatal("FFUUZZ_PRODUCT_TEST_DSN and FFUUZZ_SMOKE_BINARY are required")
		}
		t.Skip("dedicated PostgreSQL and an explicitly built FFUUZZ binary required")
	}
	if err := validateProductTestDSN(dsn); err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(binary) {
		t.Fatal("FFUUZZ_SMOKE_BINARY must be absolute")
	}
	database := productDatabase(t, dsn)
	var hits, calls atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)
	t.Cleanup(func() {
		if hits.Load() != 0 {
			t.Error("unclassified read-only input caused a physical target request")
		}
	})
	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
		if err != nil || len(raw) > 1<<20 {
			t.Error("invalid missing-input model request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		tool, arguments, err := autopilotMissingInputsDecision(raw)
		if err != nil {
			t.Error("missing-input model could not interpret actual observations:", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		call := calls.Add(1)
		encoded, _ := json.Marshal(arguments)
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"model": "autopilot-product-missing-inputs", "choices": []any{map[string]any{"finish_reason": "tool_calls", "message": map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": fmt.Sprintf("missing-input-%d", call), "type": "function", "function": map[string]any{"name": tool, "arguments": string(encoded)}}}}}}, "usage": map[string]int{"prompt_tokens": 100, "completion_tokens": 30}}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(modelServer.Close)
	profiles, _ := json.Marshal([]map[string]any{{"id": "product-missing-inputs", "enabled": true, "provider": "openai", "model": "autopilot-product-missing-inputs", "base_url": modelServer.URL + "/v1", "context_tokens": 32768, "max_tokens": 2048, "timeout": "15s"}})
	seedID, taskID := uuid.NewString(), ""
	t.Cleanup(func() { cleanupAutopilotMetadataProduct(t, database, taskID, seedID) })
	p := startProduct(t, binary, dsn, t.TempDir(), "FFUUZZ_AUTOPILOT_ENABLED=true", "FFUUZZ_LLM_BACKENDS="+string(profiles))
	origin, _ := url.Parse(target.URL)
	port, _ := strconv.Atoi(origin.Port())
	seed := model.RecordingSession{ID: seedID, Kind: model.RecordingUnclassified, SchemaVersion: 1, CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "http", Host: "127.0.0.1", Port: port, Path: "/status"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now().UTC(), DurationMs: 1, Request: model.RequestData{Method: "GET", Path: "/status"}, Response: model.ResponseData{Status: 200}}}}
	var imported operations.ImportResult
	p.mustRequest(t, http.MethodPost, "/api/v1/recordings/import", map[string]any{"sessions": []model.RecordingSession{seed}}, http.StatusCreated, &imported)
	if imported.Imported != 1 || imported.Failed != 0 {
		t.Fatal("unclassified recording import failed", imported)
	}
	created := autopilotProductCommand(t, p, "/api/v1/autopilot/tasks", contract.AutopilotCreateRequest{Goal: "Inspect the selected saved recording and preserve missing input classification without sending target traffic.", BackendID: "product-missing-inputs", Limits: contract.DefaultLimits(), PlanningMode: contract.PlanningModeSavedAnalysis}, uuid.NewString(), http.StatusCreated)
	if created.Receipt == nil {
		t.Fatal("missing task receipt")
	}
	taskID = created.Receipt.TaskID
	base := "/api/v1/autopilot/tasks/" + taskID
	snapshot := autopilotProductSnapshot(t, p, base)
	_ = autopilotProductCommand(t, p, base+"/configure", contract.AutopilotConfigureRequest{ExpectedRevision: snapshot.Task.Revision, RecordingIDs: []string{seedID}, Scope: contract.AutopilotScope{Targets: []contract.AutopilotTarget{{Origin: target.URL, AllowPaths: []string{"/status"}, ExcludePaths: []string{}, Methods: []string{"GET"}}}, Credentials: []contract.AutopilotCredential{}, Redirects: "none"}}, uuid.NewString(), http.StatusAccepted)
	_ = autopilotProductCommand(t, p, base+"/plan", nil, uuid.NewString(), http.StatusAccepted)
	productEventually(t, func() bool {
		snapshot = autopilotProductSnapshot(t, p, base)
		return snapshot.Task.State == contract.Ready && !autopilotProductTurnActive(snapshot)
	})
	if len(snapshot.Steps) != 1 || snapshot.Steps[0].Role != "recon" || !snapshot.Steps[0].Required || len(snapshot.Delegations) != 0 || hits.Load() != 0 {
		t.Fatal("missing-input planning changed the required analysis or dispatched work")
	}
	reconID := snapshot.Steps[0].ID
	start := contract.AutopilotStartRequest{ExpectedRevision: snapshot.Task.Revision, PlanVersion: snapshot.Task.PlanVersion, ConstraintsRef: snapshot.Task.ConstraintsRef}
	startKey := uuid.NewString()
	started := autopilotProductCommand(t, p, base+"/start", start, startKey, http.StatusAccepted)
	productEventually(t, func() bool {
		snapshot = autopilotProductSnapshot(t, p, base)
		return snapshot.Task.State.Terminal()
	})
	if snapshot.Task.State != contract.Partial || snapshot.Task.ReportRef == "" || len(snapshot.Delegations) != 2 || snapshot.Task.Usage.TargetAttempts != 0 || hits.Load() != 0 {
		t.Fatal("missing input was erased, falsely completed or sent to the target", snapshot.Task.State, len(snapshot.Delegations), hits.Load())
	}
	var partialResult *contract.RoleResult
	reporterReady := false
	for _, delegation := range snapshot.Delegations {
		if delegation.CleanupPending || delegation.Failure != nil || delegation.Result == nil {
			t.Fatal("a legitimate missing-input result became an execution failure", delegation.Status)
		}
		if delegation.StepID == reconID {
			if delegation.Status != "partial" || delegation.Result.Outcome != "partial" {
				t.Fatal("unusable selected input became ready")
			}
			partialResult = delegation.Result
		} else {
			reporterReady = delegation.Status == "completed" && delegation.Result.Outcome == "ready"
		}
	}
	if partialResult == nil || !reporterReady {
		t.Fatal("partial Recon or grounded Reporter was not committed")
	}
	var exported struct {
		Report contract.TaskReport   `json:"report"`
		Source contract.ReportSource `json:"source"`
	}
	reportPath := base + "/reports/" + snapshot.Task.ReportRef
	p.mustRequest(t, http.MethodGet, reportPath+"/export", nil, http.StatusOK, &exported)
	report, source := exported.Report, exported.Source
	if report.CompletionEligible || report.Fallback || !report.ReporterRequired || report.ReportingStatus != "completed" || !report.ManifestComplete || report.Accounting.TargetAttempts != 0 || report.Accounting.ChildLaunches != 2 || report.Accounting.ModelCalls != calls.Load() || report.Accounting.InputTokens != calls.Load()*100 || report.Accounting.OutputTokens != calls.Load()*30 || !slices.Contains(report.Limitations, "unfinished_steps") || len(report.PendingSteps) != 1 || report.PendingSteps[0].Ref != reconID || !report.PendingSteps[0].Required || report.PendingSteps[0].Status != "partial" {
		t.Fatal("grounded Reporter hid the unfinished required input", report)
	}
	if len(source.Steps) != 1 || source.Steps[0].Ref != reconID || source.Steps[0].Status != "partial" || !source.Steps[0].Required || source.Steps[0].Superseded || !slices.Contains(source.Gaps, "unfinished_steps") || !slices.Contains(source.BlockingGaps, "unfinished_steps") || len(source.HistoricalGaps) != 0 || len(source.Findings) != 0 || len(source.Runs) != 0 || len(source.Attempts) != 0 || !source.ManifestComplete || !source.CountsExact {
		t.Fatal("final source lost the unresolved input or invented target evidence", source)
	}
	before, _ := json.Marshal(partialResult)
	after, _ := json.Marshal(source.Steps[0].Result)
	if !bytes.Equal(before, after) {
		t.Fatal("reporting rewrote the saved partial analysis")
	}
	assertAutopilotProductBudget(t, database, taskID, calls.Load())
	beforeCalls := calls.Load()
	if again := autopilotProductCommand(t, p, base+"/start", start, startKey, http.StatusAccepted); again.Receipt == nil || started.Receipt == nil || *again.Receipt != *started.Receipt {
		t.Fatal("partial-task Start retry lost its original receipt")
	}
	autopilotProductReplay(t, p, base, snapshot)
	if calls.Load() != beforeCalls || hits.Load() != 0 {
		t.Fatal("observing the missing-input report repeated work")
	}
}

type autopilotMissingInputsRequest struct {
	Messages []autopilotProductModelMessage `json:"messages"`
	Tools    []struct {
		Function struct {
			Name       string          `json:"name"`
			Parameters json.RawMessage `json:"parameters"`
		} `json:"function"`
	} `json:"tools"`
}

func autopilotMissingInputsDecision(raw []byte) (tool string, arguments any, decisionErr error) {
	var request autopilotMissingInputsRequest
	if json.Unmarshal(raw, &request) != nil {
		return "", nil, errors.New("invalid missing-input model envelope")
	}
	parameters := map[string]json.RawMessage{}
	for _, entry := range request.Tools {
		parameters[entry.Function.Name] = entry.Function.Parameters
	}
	observations, last := autopilotProductToolObservations(request.Messages)
	if parameters["get_task_context"] != nil {
		if last != "delegate_role" {
			return autopilotProductMetadataDecision(raw)
		}
		if _, err := autopilotProductCheckPlannerRequest(raw); err != nil {
			return "", nil, err
		}
		var observed autopilot.DelegationObservation
		if json.Unmarshal(observations[last], &observed) != nil || observed.ResultRef == nil || observed.Error != nil || observed.CleanupPending || observed.RoleID == "recon" && observed.Status != "partial" || observed.RoleID == "reporter" && observed.Status != "completed" || observed.RoleID != "recon" && observed.RoleID != "reporter" {
			return "", nil, errors.New("missing-input Planner did not observe a settled partial analysis or ready report")
		}
		return "finish", map[string]string{"answer": "The required input classification is unavailable; preserve the partial analysis in the report."}, nil
	}
	role := "recon"
	if parameters["get_task_report_input"] != nil {
		role = "reporter"
	}
	var input roles.Input
	for _, message := range request.Messages {
		if message.Role == "user" && json.Unmarshal(autopilotProductJSON(message.Content), &input) == nil && input.RoleID == role {
			break
		}
	}
	if input.RoleID != role || len(input.Input.Sources) != 1 {
		return "", nil, errors.New("missing-input child lacks its actual selected source")
	}
	defer func() {
		if decisionErr == nil {
			if err := autopilotProductCheckChildFinish(raw, role, tool, arguments); err != nil {
				tool, arguments, decisionErr = "", nil, err
			}
		}
	}()
	if role == "reporter" {
		return autopilotMissingInputsReporter(input, observations, last)
	}
	if last == "" || last == "inspect_inputs" {
		name := "inspect_inputs"
		if last != "" {
			name = "get_endpoint_tree"
		}
		args, err := autopilotProductReconReadArguments(parameters[name], input.Input.Sources[0].ID, 16)
		return name, args, err
	}
	if last != "get_endpoint_tree" {
		return "", nil, errors.New("unexpected missing-input Recon observation")
	}
	data, err := autopilotMissingInputsReconData(input.Input.Sources[0].ID, observations["inspect_inputs"], observations[last])
	if err != nil {
		return "", nil, err
	}
	encoded, _ := json.Marshal(data)
	return "finish", contract.RoleResult{SchemaVersion: 1, Outcome: "partial", Summary: autopilotMissingClassification, Data: encoded, Limitations: []string{autopilotMissingClassification}, Questions: []string{}}, nil
}

func autopilotMissingInputsReconData(snapshot string, inventoryJSON, endpointsJSON []byte) (roles.ReconData, error) {
	var inventory struct {
		SnapshotID string            `json:"snapshot_id"`
		Recordings []recon.Recording `json:"recordings"`
		Gaps       []recon.Gap       `json:"gaps"`
		Items      []recon.Exchange  `json:"items"`
	}
	var endpoints struct {
		SnapshotID string            `json:"snapshot_id"`
		Items      []recon.Operation `json:"items"`
	}
	if json.Unmarshal(inventoryJSON, &inventory) != nil || json.Unmarshal(endpointsJSON, &endpoints) != nil || inventory.SnapshotID != snapshot || endpoints.SnapshotID != snapshot || len(inventory.Recordings) != 1 || inventory.Recordings[0].Kind != "unclassified" || !inventory.Recordings[0].Complete || len(inventory.Items) != 1 || len(endpoints.Items) != 1 {
		return roles.ReconData{}, errors.New("missing-input Recon did not observe its complete unclassified recording")
	}
	recording, exchange, operation := inventory.Recordings[0], inventory.Items[0], endpoints.Items[0]
	gap := slices.ContainsFunc(inventory.Gaps, func(gap recon.Gap) bool {
		return gap.RecordingID == recording.ID && gap.Code == "unclassified_recording"
	})
	if !gap || operation.Usable || exchange.RecordingID != recording.ID || exchange.OperationID != operation.ID || len(operation.ExchangeRefs) != 1 || operation.ExchangeRefs[0] != exchange.ID {
		return roles.ReconData{}, errors.New("missing-input Recon lacks an observed gap or exact unavailable operation references")
	}
	return roles.ReconData{OperationRefs: []string{operation.ID}, ExchangeRefs: []string{exchange.ID}, SetupDependencies: []roles.SetupDependency{}, Coverage: roles.Coverage{UsableOperationRefs: []string{}, MissingInputs: []string{autopilotMissingClassification}}}, nil
}

func autopilotMissingInputsReporter(input roles.Input, observations map[string]json.RawMessage, last string) (string, any, error) {
	if last == "" {
		return "get_task_report_input", map[string]int{"offset": 0, "limit": 16}, nil
	}
	var page struct {
		Summary struct {
			TaskID           string   `json:"task_id"`
			SourceRef        string   `json:"source_ref"`
			RunCount         int      `json:"run_count"`
			AttemptCount     int      `json:"attempt_count"`
			UniqueFindings   int      `json:"unique_findings"`
			Gaps             []string `json:"gaps"`
			BlockingGaps     []string `json:"blocking_gaps"`
			ManifestComplete bool     `json:"manifest_complete"`
			CountsExact      bool     `json:"counts_exact"`
		} `json:"summary"`
		StepRefs []string `json:"step_refs"`
		More     bool     `json:"more"`
	}
	if json.Unmarshal(observations["get_task_report_input"], &page) != nil || page.Summary.TaskID != input.TaskID || page.Summary.SourceRef != input.Input.Sources[0].ID || page.Summary.RunCount != 0 || page.Summary.AttemptCount != 0 || page.Summary.UniqueFindings != 0 || !page.Summary.ManifestComplete || !page.Summary.CountsExact || !slices.Contains(page.Summary.Gaps, "unfinished_steps") || !slices.Contains(page.Summary.BlockingGaps, "unfinished_steps") || len(page.StepRefs) != 1 || page.More {
		return "", nil, errors.New("missing-input Reporter did not observe the frozen unresolved source")
	}
	if last == "get_task_report_input" {
		return "get_step_result", map[string]string{"step_id": page.StepRefs[0]}, nil
	}
	var step contract.ReportStep
	if last != "get_step_result" || json.Unmarshal(observations[last], &step) != nil || step.Ref != page.StepRefs[0] || step.Role != "recon" || !step.Required || step.Status != "partial" || step.Result == nil || step.Result.Outcome != "partial" {
		return "", nil, errors.New("missing-input Reporter lost the exact required partial result")
	}
	var data roles.ReconData
	if json.Unmarshal(step.Result.Data, &data) != nil || !slices.Equal(data.Coverage.MissingInputs, []string{autopilotMissingClassification}) || len(data.Coverage.UsableOperationRefs) != 0 {
		return "", nil, errors.New("missing-input Reporter lost the actual classification gap")
	}
	encoded, _ := json.Marshal(roles.ReporterData{PriorityFindingIDs: []string{}, Recommendations: []roles.Recommendation{}})
	return "finish", contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "The saved recording remains unclassified; required analysis is partial and no target work was performed.", Data: encoded, Limitations: []string{autopilotMissingClassification}, Questions: []string{}}, nil
}

func TestAutopilotMissingInputsDecisionRequiresObservedGap(t *testing.T) {
	for _, fault := range []string{"none", "usable_operation", "missing_gap", "foreign_snapshot", "invented_exchange", "classified_recording"} {
		t.Run(fault, func(t *testing.T) {
			snapshot, recording, exchange, operation := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
			inventory := struct {
				SnapshotID string            `json:"snapshot_id"`
				Recordings []recon.Recording `json:"recordings"`
				Gaps       []recon.Gap       `json:"gaps"`
				Items      []recon.Exchange  `json:"items"`
			}{snapshot, []recon.Recording{{ID: recording, Kind: "unclassified", EntryCount: 1, SelectedCount: 1, Complete: true}}, []recon.Gap{{RecordingID: recording, Code: "unclassified_recording"}}, []recon.Exchange{{ID: exchange, RecordingID: recording, OperationID: operation}}}
			endpoints := struct {
				SnapshotID string            `json:"snapshot_id"`
				Items      []recon.Operation `json:"items"`
			}{snapshot, []recon.Operation{{ID: operation, ExchangeRefs: []string{exchange}}}}
			switch fault {
			case "usable_operation":
				endpoints.Items[0].Usable = true
			case "missing_gap":
				inventory.Gaps = nil
			case "foreign_snapshot":
				endpoints.SnapshotID = uuid.NewString()
			case "invented_exchange":
				endpoints.Items[0].ExchangeRefs[0] = uuid.NewString()
			case "classified_recording":
				inventory.Recordings[0].Kind = "independent"
			}
			inventoryJSON, _ := json.Marshal(inventory)
			endpointsJSON, _ := json.Marshal(endpoints)
			data, err := autopilotMissingInputsReconData(snapshot, inventoryJSON, endpointsJSON)
			if fault == "none" {
				if err != nil || !slices.Equal(data.OperationRefs, []string{operation}) || !slices.Equal(data.ExchangeRefs, []string{exchange}) || len(data.Coverage.UsableOperationRefs) != 0 || !slices.Equal(data.Coverage.MissingInputs, []string{autopilotMissingClassification}) {
					t.Fatal("actual unclassified source did not retain its unavailable coverage", data, err)
				}
			} else if err == nil {
				t.Fatal("controlled model invented missing input or references", fault)
			}
		})
	}
}

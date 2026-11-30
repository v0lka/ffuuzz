package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
	"github.com/v0lka/sp4rk/tools"
)

type triageToolFixture struct {
	f            fixture
	ledger       *attemptMemoryStore
	budget       *admissionStore
	host         *TriageHost
	binding      RoleBinding
	source       contract.AttemptSource
	preparations atomic.Int64
	runs         atomic.Int64
	sourceReads  atomic.Int64
}

func newTriageToolFixture(t *testing.T) *triageToolFixture {
	t.Helper()
	rawTools, _ := json.Marshal(policy.ToolNames("triage"))
	rawPolicy := strings.Replace(attemptTrafficPolicy, `["reproduce_finding"]`, string(rawTools), 1)
	f, ledger, budget, req := attemptTrafficFoundationPolicy(t, rawPolicy)
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	d := view.Document.Delegations[req.DelegationID]
	input, err := roles.ParseInput("triage", d.Execution.Input)
	if err != nil {
		t.Fatal(err)
	}
	x := &triageToolFixture{f: f, ledger: ledger, budget: budget, source: req.Source, binding: RoleBinding{TaskID: f.id, DelegationID: d.ID, StepID: d.StepID, RoleID: "triage", PlanVersion: d.PlanVersion, Input: *input}}
	attempts, err := NewAttemptHost(f.service, AttemptPorts{Prepare: func(context.Context, contract.ReproductionAttempt) (AttemptRunner, error) {
		x.preparations.Add(1)
		return func(_ context.Context, runs int) (contract.AttemptResult, error) {
			x.runs.Add(1)
			return contract.AttemptResult{Verdict: "reproduced", CompletionReason: "completed", Runs: runs, CompletedRuns: runs, MatchedRuns: runs}, nil
		}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	x.host, err = NewActiveTriageHost(f.service, TriagePorts{
		Input: func(context.Context, RoleBinding) (TriageInputInfo, error) {
			return TriageInputInfo{FindingRefs: []string{x.source.FindingID}, RunRefs: []string{x.source.OccurrenceRunID}}, nil
		},
		Detail: func(context.Context, RoleBinding, string) (TriageFindingDetail, error) {
			return TriageFindingDetail{}, contract.ErrPermission
		},
		Evidence: func(context.Context, RoleBinding, string) (TriageFindingEvidence, error) {
			return TriageFindingEvidence{}, contract.ErrPermission
		},
		Source: func(_ context.Context, _ RoleBinding, finding, run string) (contract.AttemptSource, error) {
			x.sourceReads.Add(1)
			if finding != x.source.FindingID || run != x.source.OccurrenceRunID {
				return contract.AttemptSource{}, contract.ErrPermission
			}
			return x.source, nil
		},
	}, attempts)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func triageToolByName(t *testing.T, h *TriageHost, b RoleBinding, name string) tools.Tool {
	t.Helper()
	bound, err := h.Tools(context.Background(), b)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range bound {
		if tool.Name() == name {
			return tool
		}
	}
	t.Fatal("tool not advertised", name)
	return nil
}

func (x *triageToolFixture) arguments(runs int) []byte {
	raw, _ := json.Marshal(map[string]any{"finding_ref": x.source.FindingID, "run_ref": x.source.OccurrenceRunID, "runs": runs})
	return raw
}

func TestTriageAttemptToolsRetryReservationAndExecutionOnce(t *testing.T) {
	for _, lostAck := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "deadline_acknowledgement"}[lostAck], func(t *testing.T) {
			x := newTriageToolFixture(t)
			x.ledger.mu.Lock()
			x.ledger.loseAcknowledgment = lostAck
			x.ledger.mu.Unlock()
			tool := triageToolByName(t, x.host, x.binding, "reproduce_finding")
			result, err := tool.Execute(context.Background(), x.arguments(3))
			if err != nil {
				t.Fatal(err)
			}
			var accepted triageAttemptObservation
			if json.Unmarshal([]byte(result.Content), &accepted) != nil || !validID(accepted.AttemptRef) {
				t.Fatal("attempt identity missing", result)
			}
			record, err := x.f.service.WaitReproductionAttempt(context.Background(), WaitAttemptRequest{TaskID: x.f.id, AttemptID: accepted.AttemptRef, Wait: 5 * time.Second})
			if err != nil || record.State != contract.AttemptCompleted {
				t.Fatal(record, err)
			}
			repeat, err := tool.Execute(context.Background(), x.arguments(3))
			if err != nil || !strings.Contains(repeat.Content, accepted.AttemptRef) || x.preparations.Load() != 1 || x.runs.Load() != 1 {
				t.Fatal("retry repeated owned work", repeat, err, x.preparations.Load(), x.runs.Load())
			}
			if _, err := tool.Execute(context.Background(), x.arguments(4)); !errors.Is(err, contract.ErrConflict) {
				t.Fatal("changed runs reused an execution", err)
			}
			rows, err := x.f.service.ListReproductionAttempts(context.Background(), x.f.id, 32, 0)
			if err != nil || len(rows) != 1 || len(x.budget.requests) != 0 {
				t.Fatal("unit runner changed admission or history", rows, err)
			}
			for _, private := range []string{"claim_id", "epoch", "request_key", "artifact_sha256", "snapshot_sha256"} {
				if strings.Contains(repeat.Content, private) {
					t.Fatal("private execution authority escaped into tool response", private)
				}
			}
		})
	}
}

func TestTriageAttemptToolsRejectInvalidArgumentsBeforeSources(t *testing.T) {
	x := newTriageToolFixture(t)
	reproduce := triageToolByName(t, x.host, x.binding, "reproduce_finding")
	for _, raw := range []string{
		`{}`, `null`, `[]`,
		`{"finding_ref":"` + x.source.FindingID + `","run_ref":"` + x.source.OccurrenceRunID + `","runs":2}`,
		`{"finding_ref":"` + x.source.FindingID + `","run_ref":"` + x.source.OccurrenceRunID + `","runs":21}`,
		`{"finding_ref":"` + x.source.FindingID + `","run_ref":"` + x.source.OccurrenceRunID + `","runs":null}`,
		`{"finding_ref":"` + x.source.FindingID + `","run_ref":"` + x.source.OccurrenceRunID + `","runs":3,"runs":3}`,
		`{"finding_ref":"` + x.source.FindingID + `","run_ref":"` + x.source.OccurrenceRunID + `","runs":3,"url":"http://foreign.invalid"}`,
	} {
		if _, err := reproduce.Execute(context.Background(), []byte(raw)); !errors.Is(err, contract.ErrInvalid) {
			t.Fatal("invalid tool request reached admission", raw, err)
		}
	}
	if x.sourceReads.Load() != 0 || x.preparations.Load() != 0 {
		t.Fatal("invalid tool request read a source")
	}
	for _, name := range []string{"get_reproduction_attempt", "wait_reproduction_attempt", "stop_reproduction"} {
		tool := triageToolByName(t, x.host, x.binding, name)
		for _, raw := range []string{`{}`, `{"attempt_ref":null}`, `{"attempt_ref":"` + uuid.NewString() + `","wait_ms":null}`, `{"attempt_ref":"` + uuid.NewString() + `","wait_ms":5001}`, `{"attempt_ref":"` + uuid.NewString() + `","claim_id":"` + uuid.NewString() + `"}`} {
			if _, err := tool.Execute(context.Background(), []byte(raw)); !errors.Is(err, contract.ErrInvalid) {
				t.Fatal("invalid observation request accepted", name, raw, err)
			}
		}
	}
}

func TestTriageAttemptToolsRejectForeignSelectionAndForgedBinding(t *testing.T) {
	x := newTriageToolFixture(t)
	tool := triageToolByName(t, x.host, x.binding, "reproduce_finding")
	for _, fields := range []map[string]any{{"finding_ref": uuid.NewString(), "run_ref": x.source.OccurrenceRunID, "runs": 3}, {"finding_ref": x.source.FindingID, "run_ref": uuid.NewString(), "runs": 3}} {
		if _, err := tool.Execute(context.Background(), factoryJSON(t, fields)); !errors.Is(err, contract.ErrPermission) {
			t.Fatal("foreign selection reached reservation", err)
		}
	}
	forged := x.binding
	forged.Input.Objective = "Changed outside persisted role input"
	if _, err := x.host.Tools(context.Background(), forged); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("forged role input advertised effect tools", err)
	}
	if x.sourceReads.Load() != 0 || x.preparations.Load() != 0 {
		t.Fatal("foreign selection reached source or execution")
	}
}

func TestTriageAttemptToolsCheckCurrentPermissionAndSafeErrors(t *testing.T) {
	x := newTriageToolFixture(t)
	tool := triageToolByName(t, x.host, x.binding, "reproduce_finding")
	x.host.ports.Source = func(context.Context, RoleBinding, string, string) (contract.AttemptSource, error) {
		return contract.AttemptSource{}, errors.New("PRIVATE artifact path and credential")
	}
	if _, err := tool.Execute(context.Background(), x.arguments(3)); err == nil || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal("source error exposed private text", err)
	}
	view, err := x.f.service.Get(context.Background(), x.f.id)
	if err != nil {
		t.Fatal(err)
	}
	ref := addPolicy(t, x.f, strings.Replace(attemptTrafficPolicy, `["reproduce_finding"]`, `[]`, 1))
	if _, err := x.f.service.ApproveConstraints(context.Background(), ApproveConstraintsRequest{Command: x.f.cmd("revoke-reproduction"), ConstraintsRef: ref, Limits: view.Document.Task.Limits}); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Execute(context.Background(), x.arguments(3)); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("revoked permission reached effect adapter", err)
	}
	if x.preparations.Load() != 0 {
		t.Fatal("denied effect started preparation")
	}
}

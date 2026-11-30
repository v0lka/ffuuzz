package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

func autopilotReportSealWrite(t *testing.T, previous contract.Document, usage contract.Usage) contract.Write {
	t.Helper()
	w := autopilotNextWrite(t, previous, "report_sealed")
	w.Control = true
	source, reportID := uuid.NewString(), uuid.NewString()
	body, err := json.Marshal(contract.TaskReport{SchemaVersion: 1, Kind: "task_report", TaskID: previous.Task.ID, SourceRef: source, Accounting: usage, AccountingRevision: previous.Task.Revision, CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	w.Document.ReportSeal = &contract.ReportSeal{SourceRef: source, ReportRef: reportID, Body: body}
	return w
}

func autopilotReportSnapshot(task, id, kind string, body []byte) contract.Snapshot {
	sum := sha256.Sum256(body)
	return contract.Snapshot{TaskID: task, ID: id, Kind: kind, Content: body, SHA256: hex.EncodeToString(sum[:]), ExpiresAt: time.Now().Add(time.Hour).Round(time.Microsecond).UTC(), Available: true}
}

func TestAutopilotSealedReportDeniesAllBudgetKinds(t *testing.T) {
	first := autopilotCreateWrite(uuid.NewString(), "report-epoch")
	first.Document.ReportSeal = &contract.ReportSeal{}
	view := &contract.View{Document: first.Document}
	for _, kind := range []string{"target", "model"} {
		request := budgetModelRequest(first)
		request.Kind = kind
		if err := validateBudgetAdmission(view, request, time.Now()); !errors.Is(err, contract.ErrStopped) {
			t.Fatal("sealed task admitted new budget kind", kind, err)
		}
	}
}

func TestAutopilotStoppedReportSourceSnapshotIdentity(t *testing.T) {
	taskID, sourceID := uuid.NewString(), uuid.NewString()
	source := contract.ReportSource{SchemaVersion: 1, Kind: "task_report_source", TaskID: taskID, SourceRef: sourceID}
	body, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := autopilotReportSnapshot(taskID, sourceID, "report", body)
	if !autopilotReportSourceSnapshot(snapshot) {
		t.Fatal("valid source identity rejected")
	}
	for _, change := range []func(*contract.ReportSource){
		func(source *contract.ReportSource) { source.Kind = "task_report" },
		func(source *contract.ReportSource) { source.SchemaVersion = 2 },
		func(source *contract.ReportSource) { source.TaskID = uuid.NewString() },
		func(source *contract.ReportSource) { source.SourceRef = uuid.NewString() },
	} {
		changed := source
		change(&changed)
		snapshot.Content, err = json.Marshal(changed)
		if err != nil {
			t.Fatal(err)
		}
		if autopilotReportSourceSnapshot(snapshot) {
			t.Fatal("foreign source identity accepted")
		}
	}
}

func TestLiveAutopilotReportSealFencesAccountingAndAdmission(t *testing.T) {
	s, _, first, _ := autopilotBudgetFixture(t, true)
	ctx := context.Background()
	permit, err := s.ReserveBudget(ctx, budgetModelRequest(first))
	if err != nil {
		t.Fatal(err)
	}
	w := autopilotReportSealWrite(t, first.Document, contract.Usage{})
	if _, err := s.Save(ctx, w); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("seal accepted outstanding inference", err)
	}
	if _, err := s.SettleBudget(ctx, contract.BudgetSettlement{TaskID: permit.TaskID, ID: permit.ID, Epoch: permit.Epoch, Attempted: true, InputTokens: 10, OutputTokens: 5}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(ctx, w); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("seal accepted stale accounting cut", err)
	}
	w = autopilotReportSealWrite(t, first.Document, contract.Usage{ModelCalls: 1, InputTokens: 10, OutputTokens: 5})
	if _, err := s.Save(ctx, w); err != nil {
		t.Fatal("settled exact accounting failed", err)
	}
	if _, err := s.ReserveBudget(ctx, budgetModelRequest(w)); !errors.Is(err, contract.ErrStopped) {
		t.Fatal("sealed task admitted new inference", err)
	}
	if receipt, err := s.Save(ctx, w); err != nil || receipt != w.Receipt {
		t.Fatal("seal retry lost accepted identity", receipt, err)
	}
	for _, alter := range []func(*contract.ReportSeal) *contract.ReportSeal{
		func(*contract.ReportSeal) *contract.ReportSeal { return nil },
		func(seal *contract.ReportSeal) *contract.ReportSeal { seal.ReportRef = uuid.NewString(); return seal },
		func(seal *contract.ReportSeal) *contract.ReportSeal { seal.SourceRef = uuid.NewString(); return seal },
		func(seal *contract.ReportSeal) *contract.ReportSeal { seal.Body = append(seal.Body, '\n'); return seal },
	} {
		changed := autopilotNextWrite(t, w.Document, "alter_seal")
		changed.Control = true
		changed.Document.ReportSeal = alter(changed.Document.ReportSeal)
		if _, err := s.Save(ctx, changed); !errors.Is(err, contract.ErrConflict) {
			t.Fatal("accepted seal changed", err)
		}
	}
	if err := s.RequestStop(ctx, w.Document.Task.ID); err != nil {
		t.Fatal(err)
	}
	finish := autopilotNextWrite(t, w.Document, "cancelled")
	finish.Document.Task.State, finish.Control, finish.AllowStopped = contract.Cancelled, true, true
	if _, err := s.Save(ctx, finish); err != nil {
		t.Fatal("seal blocked terminal bookkeeping", err)
	}
	in := autopilotReportSnapshot(w.Document.Task.ID, w.Document.ReportSeal.ReportRef, "task_report", w.Document.ReportSeal.Body)
	if err := s.PutSnapshot(ctx, in, first.Document.Task.Epoch); err != nil {
		t.Fatal("exact sealed output unavailable after Stop/terminal", err)
	}
	if err := s.PutSnapshot(ctx, in, first.Document.Task.Epoch); err != nil {
		t.Fatal("exact output retry failed", err)
	}
	stored, err := s.GetSnapshot(ctx, in.TaskID, in.ID)
	if err != nil || !reflect.DeepEqual(stored.Content, in.Content) {
		t.Fatal("sealed output bytes changed", stored, err)
	}
	changed := autopilotReportSnapshot(in.TaskID, uuid.NewString(), "task_report", in.Content)
	if err := s.PutSnapshot(ctx, changed, first.Document.Task.Epoch); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("unsealed output identity accepted", err)
	}
}

func TestLiveAutopilotReportSealRequiresControlAndValidIdentity(t *testing.T) {
	_, s, first := autopilotFixture(t)
	ctx := context.Background()
	for name, change := range map[string]func(*contract.Write){
		"ordinary": func(w *contract.Write) { w.Control = false },
		"source":   func(w *contract.Write) { w.Document.ReportSeal.SourceRef = "invalid" },
		"report":   func(w *contract.Write) { w.Document.ReportSeal.ReportRef = "invalid" },
		"body":     func(w *contract.Write) { w.Document.ReportSeal.Body = []byte(`{"kind":"task_report"}`) },
		"task": func(w *contract.Write) {
			var report contract.TaskReport
			_ = json.Unmarshal(w.Document.ReportSeal.Body, &report)
			report.TaskID = uuid.NewString()
			w.Document.ReportSeal.Body, _ = json.Marshal(report)
		},
		"size": func(w *contract.Write) { w.Document.ReportSeal.Body = make([]byte, contract.MaxTaskReportBytes+1) },
	} {
		t.Run(name, func(t *testing.T) {
			w := autopilotReportSealWrite(t, first.Document, contract.Usage{})
			change(&w)
			if _, err := s.Save(ctx, w); !errors.Is(err, contract.ErrInvalid) {
				t.Fatal("invalid seal accepted", err)
			}
		})
	}
}

func TestLiveAutopilotReportSealAndBudgetReservationSerialize(t *testing.T) {
	s, pool, _, _ := autopilotBudgetFixture(t, true)
	ctx := context.Background()
	for range 8 {
		first := autopilotCreateWrite(uuid.NewString(), "report-race-epoch")
		if _, err := s.Save(ctx, first); err != nil {
			t.Fatal(err)
		}
		seal := autopilotReportSealWrite(t, first.Document, contract.Usage{})
		var sealErr, reserveErr error
		var wg sync.WaitGroup
		wg.Go(func() { _, sealErr = s.Save(ctx, seal) })
		wg.Go(func() { _, reserveErr = s.ReserveBudget(ctx, budgetModelRequest(first)) })
		wg.Wait()
		if (sealErr == nil) == (reserveErr == nil) || sealErr != nil && !errors.Is(sealErr, contract.ErrConflict) || reserveErr != nil && !errors.Is(reserveErr, contract.ErrConflict) {
			t.Fatal("seal and live inference were both accepted or both lost", sealErr, reserveErr)
		}
	}
	assertBatchQuota(t, &Database{DB: pool})
}

func TestLiveAutopilotReportSealRejectsOutstandingAttemptAndAttemptWriters(t *testing.T) {
	f := newAttemptDBFixture(t, false)
	ctx := context.Background()
	reserved := reserveAttemptDB(t, f)
	seal := autopilotReportSealWrite(t, reserved.Write.Document, contract.Usage{})
	if _, err := f.store.Save(ctx, seal); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("seal accepted an outstanding attempt", err)
	}
	terminal := f.attempt
	terminal.State, terminal.CancelRequested, terminal.FinishedAt = contract.AttemptCancelled, true, time.Now().Round(time.Microsecond).UTC()
	terminal.Result.CompletionReason, terminal.Result.ErrorCode = "cancelled", "CANCELLED"
	completed := attemptDBWrite(t, reserved.Write.Document, terminal, false, contract.AttemptReserved, "")
	if _, err := f.store.SaveAttempt(ctx, completed); err != nil {
		t.Fatal(err)
	}
	seal = autopilotReportSealWrite(t, completed.Write.Document, contract.Usage{})
	if _, err := f.store.Save(ctx, seal); err != nil {
		t.Fatal(err)
	}
	duplicate := attemptDBWrite(t, seal.Document, terminal, false, contract.AttemptCancelled, "")
	if _, err := f.store.SaveAttempt(ctx, duplicate); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("attempt writer bypassed seal", err)
	}
	duplicate.Write.Document.ReportSeal = nil
	if _, err := f.store.SaveAttempt(ctx, duplicate); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("attempt writer removed seal", err)
	}
}

func TestLiveAutopilotReportSnapshotReservedCapacityAndStoppedSource(t *testing.T) {
	_, s, first := autopilotFixture(t)
	ctx := context.Background()
	for range contract.MaxOrdinarySnapshots {
		in := autopilotTestSnapshot(first.Document.Task.ID, "ordinary fixture", time.Now().Add(time.Hour))
		if err := s.PutSnapshot(ctx, in, first.Document.Task.Epoch); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PutSnapshot(ctx, autopilotTestSnapshot(first.Document.Task.ID, "overflow", time.Now().Add(time.Hour)), first.Document.Task.Epoch); !errors.Is(err, contract.ErrLimit) {
		t.Fatal("ordinary snapshots consumed report reserve", err)
	}
	if err := s.RequestStop(ctx, first.Document.Task.ID); err != nil {
		t.Fatal(err)
	}
	bad := autopilotReportSnapshot(first.Document.Task.ID, uuid.NewString(), "report", []byte(`{"kind":"untrusted"}`))
	if err := s.PutSnapshot(ctx, bad, first.Document.Task.Epoch); !errors.Is(err, contract.ErrStopped) {
		t.Fatal("arbitrary report bytes accepted after Stop", err)
	}
	var sourceID string
	for range contract.MaxReportVersions {
		sourceID = uuid.NewString()
		body, err := json.Marshal(contract.ReportSource{SchemaVersion: 1, Kind: "task_report_source", TaskID: first.Document.Task.ID, SourceRef: sourceID})
		if err != nil {
			t.Fatal(err)
		}
		in := autopilotReportSnapshot(first.Document.Task.ID, sourceID, "report", body)
		if err := s.PutSnapshot(ctx, in, first.Document.Task.Epoch); err != nil {
			t.Fatal("reserved source unavailable after Stop", err)
		}
	}
	overflowID := uuid.NewString()
	body, _ := json.Marshal(contract.ReportSource{SchemaVersion: 1, Kind: "task_report_source", TaskID: first.Document.Task.ID, SourceRef: overflowID})
	if err := s.PutSnapshot(ctx, autopilotReportSnapshot(first.Document.Task.ID, overflowID, "report", body), first.Document.Task.Epoch); !errors.Is(err, contract.ErrLimit) {
		t.Fatal("report source cap exceeded", err)
	}
	seal := autopilotReportSealWrite(t, first.Document, contract.Usage{})
	seal.AllowStopped, seal.Document.Task.State = true, contract.Stopping
	if _, err := s.Save(ctx, seal); err != nil {
		t.Fatal(err)
	}
	in := autopilotReportSnapshot(first.Document.Task.ID, seal.Document.ReportSeal.ReportRef, "task_report", seal.Document.ReportSeal.Body)
	if err := s.PutSnapshot(ctx, in, first.Document.Task.Epoch); err != nil {
		t.Fatal("ordinary/source capacity blocked sealed report", err)
	}
}

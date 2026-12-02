package db

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
)

func autopilotBudgetFixture(t *testing.T, planning bool) (*AutopilotStore, *sqlx.DB, contract.Write, string) {
	t.Helper()
	pool, err := sqlx.Connect("postgres", migrationFixture(t, 46))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	s := NewAutopilotStore(pool)
	w := autopilotCreateWrite(uuid.NewString(), "budget-epoch")
	resourceID := uuid.NewString()
	if !planning {
		stepID, actionID, delegationID := uuid.NewString(), uuid.NewString(), uuid.NewString()
		w.Document.Task.State = contract.Running
		w.Document.Task.StartedAt = time.Now().UTC()
		w.Document.Task.DeadlineAt = time.Now().Add(time.Hour).UTC()
		w.Document.Task.ApprovedConstraintsRef = uuid.NewString()
		w.Document.Steps[stepID] = contract.Step{ID: stepID, Role: "fuzzer", Status: "completed"}
		w.Document.Delegations[delegationID] = contract.Delegation{ID: delegationID, StepID: stepID, Status: "completed"}
		w.Document.Actions[actionID] = contract.Action{ID: actionID, StepID: stepID, Kind: "campaign_start", Status: "completed"}
		w.Document.Resources[resourceID] = contract.Resource{ID: resourceID, ActionID: actionID, Kind: "run", ResourceID: uuid.NewString(), RunID: uuid.NewString(), Status: "active"}
	}
	if _, err = s.Save(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	return s, pool, w, resourceID
}

func budgetModelRequest(w contract.Write) contract.BudgetRequest {
	return contract.BudgetRequest{ID: uuid.NewString(), TaskID: w.Document.Task.ID, TaskRevision: w.Document.Task.Revision, Epoch: w.Document.Task.Epoch, Kind: "model", PolicyRef: w.Document.Task.ApprovedConstraintsRef, BackendID: w.Document.Task.BackendID, InputTokens: 100, OutputTokens: 128}
}

func TestLiveAutopilotBudgetCountsBeyondCommandReceipts(t *testing.T) {
	s, pool, w, resource := autopilotBudgetFixture(t, false)
	ctx := context.Background()
	for range 1000 {
		req := contract.BudgetRequest{ID: uuid.NewString(), TaskID: w.Document.Task.ID, TaskRevision: w.Document.Task.Revision, Epoch: w.Document.Task.Epoch, Kind: "target", PolicyRef: w.Document.Task.ApprovedConstraintsRef, ResourceID: resource}
		p, err := s.ReserveBudget(ctx, req)
		if err != nil || !p.Fresh {
			t.Fatal("target reservation failed", p, err)
		}
		if _, err = s.SettleBudget(ctx, contract.BudgetSettlement{ID: p.ID, TaskID: p.TaskID, Epoch: p.Epoch, Attempted: true}); err != nil {
			t.Fatal(err)
		}
	}
	v, err := s.Get(ctx, w.Document.Task.ID)
	if err != nil || v.Document.Task.Usage.TargetAttempts != 1000 || len(v.Document.Receipts) != 1 || len(v.Document.Events) != 1 {
		t.Fatal("budget consumed journal capacity or lost usage", v, err)
	}
	if _, err = s.ReserveBudget(ctx, contract.BudgetRequest{ID: uuid.NewString(), TaskID: w.Document.Task.ID, TaskRevision: w.Document.Task.Revision, Epoch: w.Document.Task.Epoch, Kind: "target", PolicyRef: w.Document.Task.ApprovedConstraintsRef, ResourceID: resource}); !errors.Is(err, contract.ErrBudget) {
		t.Fatal("1001st attempt admitted", err)
	}
	assertBatchQuota(t, &Database{DB: pool})
}

func TestLiveAutopilotBudgetLastPermitRace(t *testing.T) {
	s, pool, w, resource := autopilotBudgetFixture(t, false)
	wNext := autopilotNextWrite(t, w.Document, "one_attempt")
	wNext.Document.Task.Limits.TargetAttempts = 1
	if _, err := s.Save(context.Background(), wNext); err != nil {
		t.Fatal(err)
	}
	var accepted atomic.Int64
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			p, err := s.ReserveBudget(context.Background(), contract.BudgetRequest{ID: uuid.NewString(), TaskID: w.Document.Task.ID, TaskRevision: wNext.Document.Task.Revision, Epoch: w.Document.Task.Epoch, Kind: "target", PolicyRef: w.Document.Task.ApprovedConstraintsRef, ResourceID: resource})
			if err == nil && p.Fresh {
				accepted.Add(1)
			} else if !errors.Is(err, contract.ErrBudget) {
				t.Errorf("unexpected admission error %v", err)
			}
		})
	}
	wg.Wait()
	if accepted.Load() != 1 {
		t.Fatal("shared budget race", accepted.Load())
	}
	assertBatchQuota(t, &Database{DB: pool})
}

func TestLiveAutopilotBudgetModelLimitsAndRefunds(t *testing.T) {
	s, _, w, _ := autopilotBudgetFixture(t, true)
	ctx := context.Background()
	first := budgetModelRequest(w)
	p, err := s.ReserveBudget(ctx, first)
	if err != nil || !p.Fresh {
		t.Fatal(p, err)
	}
	duplicate, err := s.ReserveBudget(ctx, first)
	if err != nil || duplicate.Fresh || duplicate.ID != p.ID {
		t.Fatal("duplicate grants effect", duplicate, err)
	}
	changed := first
	changed.OutputTokens++
	if _, err = s.ReserveBudget(ctx, changed); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("changed reservation accepted", err)
	}
	unsent := contract.BudgetSettlement{ID: p.ID, TaskID: p.TaskID, Epoch: p.Epoch}
	if _, err = s.SettleBudget(ctx, unsent); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SettleBudget(ctx, unsent); err != nil {
		t.Fatal("settlement retry", err)
	}
	for range 6 {
		req := budgetModelRequest(w)
		p, err = s.ReserveBudget(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.SettleBudget(ctx, contract.BudgetSettlement{ID: p.ID, TaskID: p.TaskID, Epoch: p.Epoch, Attempted: true, InputTokens: 12, OutputTokens: 4}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.ReserveBudget(ctx, budgetModelRequest(w)); !errors.Is(err, contract.ErrBudget) {
		t.Fatal("seventh prestart call admitted", err)
	}
	view, err := s.GetBudget(ctx, w.Document.Task.ID)
	if err != nil || view.Usage.ModelCalls != 6 || view.PreStartCalls != 6 || view.Usage.InputTokens != 72 || view.Estimated || view.Exhausted {
		t.Fatal("usage/refund mismatch", view, err)
	}
}

func TestLiveAutopilotBudgetHaltCrossesKindsAndRecovery(t *testing.T) {
	s, _, w, resource := autopilotBudgetFixture(t, false)
	ctx := context.Background()
	next := autopilotNextWrite(t, w.Document, "one_attempt")
	next.Document.Task.Limits.TargetAttempts = 1
	if _, err := s.Save(ctx, next); err != nil {
		t.Fatal(err)
	}
	req := contract.BudgetRequest{ID: uuid.NewString(), TaskID: w.Document.Task.ID, TaskRevision: next.Document.Task.Revision, Epoch: w.Document.Task.Epoch, Kind: "target", PolicyRef: w.Document.Task.ApprovedConstraintsRef, ResourceID: resource}
	p, err := s.ReserveBudget(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	req.ID = uuid.NewString()
	if _, err = s.ReserveBudget(ctx, req); !errors.Is(err, contract.ErrBudget) {
		t.Fatal("hard budget did not halt", err)
	}
	if _, err = s.ReserveBudget(ctx, budgetModelRequest(next)); !errors.Is(err, contract.ErrBudget) {
		t.Fatal("target exhaustion left model admitted", err)
	}
	blocked := autopilotNextWrite(t, next.Document, "action_accepted")
	if _, err = s.Save(ctx, blocked); !errors.Is(err, contract.ErrBudget) {
		t.Fatal("ordinary command bypassed budget halt", err)
	}
	if _, err = s.SettleBudget(ctx, contract.BudgetSettlement{ID: p.ID, TaskID: p.TaskID, Epoch: p.Epoch, Attempted: true}); err != nil {
		t.Fatal("halt blocked bookkeeping", err)
	}
	if err = s.Recover(ctx, "new-epoch"); err != nil {
		t.Fatal(err)
	}
	budget, err := s.GetBudget(ctx, w.Document.Task.ID)
	if err != nil || !budget.Exhausted || budget.Usage.TargetAttempts != 1 {
		t.Fatal("recovery erased hard halt", budget, err)
	}
}

func TestLiveAutopilotBudgetSettlementAtFullQuotaAfterStop(t *testing.T) {
	s, pool, w, _ := autopilotBudgetFixture(t, false)
	ctx := context.Background()
	p, err := s.ReserveBudget(ctx, budgetModelRequest(w))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(`UPDATE storage_budget SET max_bytes=used_bytes,max_rows=used_rows WHERE id`); err != nil {
		t.Fatal(err)
	}
	if err = s.RequestStop(ctx, w.Document.Task.ID); err != nil {
		t.Fatal(err)
	}
	settlement := contract.BudgetSettlement{ID: p.ID, TaskID: p.TaskID, Epoch: p.Epoch, Attempted: true, InputTokens: 500_000_000, OutputTokens: 1_000_000_000}
	if _, err = s.SettleBudget(ctx, settlement); err != nil {
		t.Fatal("prepaid settlement requires new capacity", err)
	}
	if _, err = s.SettleBudget(ctx, settlement); err != nil {
		t.Fatal("duplicate settlement", err)
	}
	view, err := s.GetBudget(ctx, w.Document.Task.ID)
	if err != nil || view.Usage.InputTokens != 500_000_000 || view.Usage.OutputTokens != 1_000_000_000 || view.Estimated || !view.Exhausted {
		t.Fatal("reported overreserve usage was clipped", view, err)
	}
	assertBatchQuota(t, &Database{DB: pool})
}

func TestLiveAutopilotBudgetRecoveryAndDocumentWrites(t *testing.T) {
	s, pool, w, _ := autopilotBudgetFixture(t, false)
	ctx := context.Background()
	req := budgetModelRequest(w)
	p, err := s.ReserveBudget(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	// A stale copied document must never overwrite the authoritative ledger.
	next := autopilotNextWrite(t, w.Document, "unrelated_command")
	if _, err = s.Save(ctx, next); err != nil {
		t.Fatal(err)
	}
	view, err := s.Get(ctx, w.Document.Task.ID)
	if err != nil || view.Document.Task.Usage.ModelCalls != 1 {
		t.Fatal("document erased budget", view, err)
	}
	if err = s.Recover(ctx, "new-epoch"); err != nil {
		t.Fatal(err)
	}
	duplicate, err := s.ReserveBudget(ctx, req)
	if err != nil || duplicate.Fresh || duplicate.Status != "unknown" {
		t.Fatal("recovery replayed or erased unknown permit", duplicate, err)
	}
	budget, err := s.GetBudget(ctx, w.Document.Task.ID)
	if err != nil || budget.Usage.ModelCalls != 1 || budget.Usage.InputTokens != p.InputTokens || !budget.Estimated {
		t.Fatal("recovery refunded unknown usage", budget, err)
	}
	if _, err = s.SettleBudget(ctx, contract.BudgetSettlement{ID: p.ID, TaskID: p.TaskID, Epoch: p.Epoch, Attempted: true, InputTokens: 5, OutputTokens: 5}); !errors.Is(err, contract.ErrOwnership) {
		t.Fatal("old runtime settled", err)
	}
	if _, err = s.SettleBudget(ctx, contract.BudgetSettlement{ID: p.ID, TaskID: p.TaskID, Epoch: "new-epoch"}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("recovery refunded unknown delivery", err)
	}
	assertBatchQuota(t, &Database{DB: pool})
}

func TestLiveAutopilotBudgetMigrationRoundTrip(t *testing.T) {
	pool, err := sqlx.Connect("postgres", migrationFixture(t, 44))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	up, err := migrationsFS.ReadFile("migrations/045_autopilot_budgets.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	down, err := migrationsFS.ReadFile("migrations/045_autopilot_budgets.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	s := NewAutopilotStore(pool)
	w := autopilotCreateWrite(uuid.NewString(), "epoch")
	if _, err = s.Save(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err = pool.Exec(string(up)); err != nil {
			t.Fatal(err)
		}
		var predicate string
		if err = pool.Get(&predicate, `SELECT pg_get_expr(i.indpred,i.indrelid) FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relname='autopilot_budget_permit_outstanding'`); err != nil || !strings.Contains(predicate, "reserved") || !strings.Contains(predicate, "unknown") {
			t.Fatal("outstanding observations lack bounded active-permit index", predicate, err)
		}
		if _, err = s.ReserveBudget(context.Background(), budgetModelRequest(w)); err != nil {
			t.Fatal(err)
		}
		assertBatchQuota(t, &Database{DB: pool})
		if _, err = pool.Exec(string(down)); err != nil {
			t.Fatal(err)
		}
		assertBatchQuota(t, &Database{DB: pool})
	}
}

func TestLiveAutopilotBudgetTotalCallsAndNarrowing(t *testing.T) {
	s, _, w, _ := autopilotBudgetFixture(t, false)
	ctx := context.Background()
	for range 40 {
		p, err := s.ReserveBudget(ctx, budgetModelRequest(w))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.SettleBudget(ctx, contract.BudgetSettlement{ID: p.ID, TaskID: p.TaskID, Epoch: p.Epoch, Attempted: true, InputTokens: 100, OutputTokens: 128}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ReserveBudget(ctx, budgetModelRequest(w)); !errors.Is(err, contract.ErrBudget) {
		t.Fatal("41st model call admitted", err)
	}
	next := autopilotNextWrite(t, w.Document, "lower_limits")
	next.Document.Task.Limits.ModelCalls = 100
	next.Document.Task.Limits.Tokens = 100
	// Trusted bookkeeping can update retained facts but cannot reopen a halt.
	next.AllowStopped = true
	if _, err := s.Save(ctx, next); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReserveBudget(ctx, budgetModelRequest(w)); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("stale limits accepted", err)
	}
	if _, err := s.ReserveBudget(ctx, budgetModelRequest(next)); !errors.Is(err, contract.ErrBudget) {
		t.Fatal("narrowed tokens ignored", err)
	}
	view, err := s.Get(ctx, w.Document.Task.ID)
	if err != nil || view.Document.Task.Usage.ModelCalls != 40 || view.Document.Task.Usage.InputTokens != 4000 {
		t.Fatal("narrowing erased history", view, err)
	}
}

func TestLiveAutopilotBudgetTerminalCommitFence(t *testing.T) {
	s, pool, w, _ := autopilotBudgetFixture(t, true)
	ctx := context.Background()
	p, err := s.ReserveBudget(ctx, budgetModelRequest(w))
	if err != nil {
		t.Fatal(err)
	}
	next := autopilotNextWrite(t, w.Document, "task_finalized")
	next.Document.Task.State = contract.Partial
	next.Control = true
	if _, err = s.Save(ctx, next); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("terminal commit raced live inference", err)
	}
	view, err := s.GetBudget(ctx, w.Document.Task.ID)
	if err != nil || view.Outstanding != 1 {
		t.Fatal("outstanding permit hidden", view, err)
	}
	if _, err = s.SettleBudget(ctx, contract.BudgetSettlement{ID: p.ID, TaskID: p.TaskID, Epoch: p.Epoch, Attempted: true, InputTokens: 10, OutputTokens: 5}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Save(ctx, next); err != nil {
		t.Fatal("settled inference blocked terminal commit", err)
	}
	assertBatchQuota(t, &Database{DB: pool})
}

func TestLiveAutopilotBudgetRecoveryFindsTerminalUnknown(t *testing.T) {
	s, pool, w, _ := autopilotBudgetFixture(t, true)
	ctx := context.Background()
	p, err := s.ReserveBudget(ctx, budgetModelRequest(w))
	if err != nil {
		t.Fatal(err)
	}
	// Simulate historical damage without passing the guarded terminal writer.
	if _, err = pool.Exec(`UPDATE autopilot_tasks SET document=jsonb_set(document,'{task,state}','"partial"'::jsonb) WHERE id=$1`, w.Document.Task.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.Recover(ctx, "new-epoch"); err != nil {
		t.Fatal(err)
	}
	v, err := s.Get(ctx, w.Document.Task.ID)
	if err != nil || v.Document.Task.State != contract.Interrupted || v.Document.Task.Epoch != "new-epoch" {
		t.Fatal("recovery missed terminal task's outstanding permit", v, err)
	}
	got, err := readBudgetPermit(ctx, pool, p.TaskID, p.ID)
	if err != nil || got.Permit.Status != "unknown" {
		t.Fatal("unknown permit lost", got, err)
	}
	assertBatchQuota(t, &Database{DB: pool})
}

package db

import (
	"context"
	"errors"
	"sync"
	"testing"

	"ffuuzz/internal/autopilot/contract"
)

func TestLiveAutopilotBudgetRevisionReserveSettleAndRetries(t *testing.T) {
	store, pool, write, resource := autopilotBudgetFixture(t, false)
	ctx := context.Background()
	id := write.Document.Task.ID
	var original string
	if err := pool.Get(&original, `SELECT document::text FROM autopilot_tasks WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	check := func(revision, calls, input, output, targets int64) {
		t.Helper()
		view, err := store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		usage := view.Document.Task.Usage
		if view.BudgetRevision != revision || usage.ModelCalls != calls || usage.InputTokens != input || usage.OutputTokens != output || usage.TargetAttempts != targets || view.Document.Task.Revision != write.Document.Task.Revision || view.Document.LastSeq != write.Document.LastSeq {
			t.Fatalf("budget revision/usage mismatch: %+v", view)
		}
		var current string
		if err := pool.Get(&current, `SELECT document::text FROM autopilot_tasks WHERE id=$1`, id); err != nil || current != original {
			t.Fatal("budget rewrote task document", err)
		}
	}
	check(0, 0, 0, 0, 0)
	request := budgetModelRequest(write)
	permit, err := store.ReserveBudget(ctx, request)
	if err != nil || !permit.Fresh {
		t.Fatal(permit, err)
	}
	check(1, 1, 100, 128, 0)
	if retry, err := store.ReserveBudget(ctx, request); err != nil || retry.Fresh {
		t.Fatal("reservation retry", retry, err)
	}
	check(1, 1, 100, 128, 0)
	changed := request
	changed.OutputTokens++
	if _, err := store.ReserveBudget(ctx, changed); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
	check(1, 1, 100, 128, 0)
	settlement := contract.BudgetSettlement{ID: permit.ID, TaskID: id, Epoch: permit.Epoch, Attempted: true, InputTokens: 12, OutputTokens: 4}
	if _, err := store.SettleBudget(ctx, settlement); err != nil {
		t.Fatal(err)
	}
	check(2, 1, 12, 4, 0)
	if _, err := store.SettleBudget(ctx, settlement); err != nil {
		t.Fatal("settlement retry", err)
	}
	check(2, 1, 12, 4, 0)
	settlement.InputTokens++
	if _, err := store.SettleBudget(ctx, settlement); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
	check(2, 1, 12, 4, 0)
	unsent, err := store.ReserveBudget(ctx, budgetModelRequest(write))
	if err != nil {
		t.Fatal(err)
	}
	check(3, 2, 112, 132, 0)
	if _, err := store.SettleBudget(ctx, contract.BudgetSettlement{ID: unsent.ID, TaskID: id, Epoch: unsent.Epoch}); err != nil {
		t.Fatal(err)
	}
	check(4, 1, 12, 4, 0)
	request = contract.BudgetRequest{ID: request.ID, TaskID: id, TaskRevision: write.Document.Task.Revision, Epoch: write.Document.Task.Epoch, Kind: "target", PolicyRef: write.Document.Task.ApprovedConstraintsRef, ResourceID: resource}
	// A different kind cannot reuse a previously admitted identity.
	if _, err := store.ReserveBudget(ctx, request); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
	check(4, 1, 12, 4, 0)
	request.ID = resource
	target, err := store.ReserveBudget(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	check(5, 1, 12, 4, 1)
	if _, err := store.SettleBudget(ctx, contract.BudgetSettlement{ID: target.ID, TaskID: id, Epoch: target.Epoch}); err != nil {
		t.Fatal(err)
	}
	check(6, 1, 12, 4, 0)
}

func TestLiveAutopilotBudgetRevisionConcurrentWrites(t *testing.T) {
	store, _, write, _ := autopilotBudgetFixture(t, false)
	ctx := context.Background()
	var workers sync.WaitGroup
	errors := make(chan error, 8)
	for range 8 {
		workers.Go(func() {
			permit, err := store.ReserveBudget(ctx, budgetModelRequest(write))
			if err == nil {
				_, err = store.SettleBudget(ctx, contract.BudgetSettlement{ID: permit.ID, TaskID: permit.TaskID, Epoch: permit.Epoch, Attempted: true, InputTokens: 12, OutputTokens: 4})
			}
			errors <- err
		})
	}
	workers.Wait()
	close(errors)
	for err := range errors {
		if err != nil {
			t.Fatal(err)
		}
	}
	view, err := store.Get(ctx, write.Document.Task.ID)
	if err != nil || view.BudgetRevision != 16 || view.Document.Task.Usage.ModelCalls != 8 || view.Document.Task.Usage.InputTokens != 96 || view.Document.Task.Usage.OutputTokens != 32 || view.Document.Task.Revision != write.Document.Task.Revision || view.Document.LastSeq != write.Document.LastSeq {
		t.Fatal("concurrent ledger writes lost a version or changed the journal", view, err)
	}
}

func TestLiveAutopilotBudgetRevisionExhaustionAndLegacy(t *testing.T) {
	store, pool, write, _ := autopilotBudgetFixture(t, true)
	ctx := context.Background()
	id := write.Document.Task.ID
	request := budgetModelRequest(write)
	permit, err := store.ReserveBudget(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	// An existing ledger without a version remains readable and starts at zero.
	if _, err := pool.Exec(`UPDATE autopilot_budget_state SET document=document-'revision' WHERE task_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	view, err := store.Get(ctx, id)
	if err != nil || view.BudgetRevision != 0 || view.Document.Task.Usage.InputTokens != 100 {
		t.Fatal(view, err)
	}
	if _, err := store.SettleBudget(ctx, contract.BudgetSettlement{ID: permit.ID, TaskID: id, Epoch: permit.Epoch, Attempted: true, InputTokens: 12, OutputTokens: 4}); err != nil {
		t.Fatal(err)
	}
	view, err = store.Get(ctx, id)
	if err != nil || view.BudgetRevision != 1 || view.Document.Task.Usage.InputTokens != 12 {
		t.Fatal(view, err)
	}
	// Refuse a fresh request that cannot fit, persisting exhaustion exactly once.
	request = budgetModelRequest(write)
	request.InputTokens = write.Document.Task.Limits.Tokens
	for range 2 {
		if _, err := store.ReserveBudget(ctx, request); !errors.Is(err, contract.ErrBudget) {
			t.Fatal(err)
		}
		view, err = store.Get(ctx, id)
		if err != nil || view.BudgetRevision != 2 || view.Document.Task.Usage.ModelCalls != 1 {
			t.Fatal(view, err)
		}
	}
}

package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	spark "github.com/v0lka/sp4rk/llm"
)

func TestOrphanWithUnreadableInputInterruptsWithoutRepeatingEffects(t *testing.T) {
	for _, cleanupFailure := range []bool{false, true} {
		t.Run(map[bool]string{false: "cleanup_succeeds", true: "cleanup_pending"}[cleanupFailure], func(t *testing.T) {
			f, _, budget, host, binding, attempt := triageAttemptResultFixture(t, true)
			var calls, cleanupCalls atomic.Int32
			ports := factoryRacePorts(t, f, func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls.Add(1)
				return nil, contract.ErrRoleUnavailable
			})
			ports.Cleanup = func(ctx context.Context, b RoleBinding) error {
				cleanupCalls.Add(1)
				if cleanupFailure {
					return errors.New("PRIVATE_CLEANUP_FAILURE")
				}
				return host.Cleanup(ctx, b)
			}
			factory := factoryRaceNew(t, f, ports)
			f.store.mu.Lock()
			stored := f.store.docs[f.id]
			d := stored.Document.Delegations[binding.DelegationID]
			d.Execution.Input = []byte(`{"PRIVATE_CORRUPTED_INPUT":true}`)
			claim, digest := d.Execution.ClaimID, d.Execution.InputSHA256
			stored.Document.Delegations[d.ID] = d
			f.store.docs[f.id] = stored
			f.store.mu.Unlock()
			req := DelegateRoleRequest{TaskID: f.id, StepID: binding.StepID, PlanVersion: binding.PlanVersion}
			for range 2 {
				observation, err := factory.DelegateRole(context.Background(), req)
				if err != nil || observation.Status != "interrupted" || observation.CleanupPending != cleanupFailure || observation.Error == nil || observation.Error.Code != "INTERRUPTED" || observation.ResultRef != nil {
					t.Fatal("orphan did not settle truthfully", observation, err)
				}
				raw, _ := json.Marshal(observation)
				if strings.Contains(string(raw), "PRIVATE_") {
					t.Fatal("corrupted input escaped through observation")
				}
			}
			if calls.Load() != 0 || cleanupCalls.Load() != 1 || len(budget.requests) != 0 || len(budget.settlements) != 0 {
				t.Fatal("orphan recovery repeated effects", calls.Load(), cleanupCalls.Load())
			}
			view, err := f.service.Get(context.Background(), f.id)
			if err != nil {
				t.Fatal(err)
			}
			after := view.Document.Delegations[binding.DelegationID]
			if after.Execution.ClaimID != claim || after.Execution.InputSHA256 != digest || !reflect.DeepEqual(after.Execution.Input, d.Execution.Input) {
				t.Fatal("recovery rewrote accepted identity or input")
			}
			current, err := f.service.GetReproductionAttempt(context.Background(), f.id, attempt.ID)
			if err != nil || current.Owner != attempt.Owner || current.Source != attempt.Source || current.ClaimID != attempt.ClaimID {
				t.Fatal("recovery changed attempt ownership", current, err)
			}
			if !cleanupFailure && current.State != contract.AttemptCancelled {
				t.Fatal("owned attempt was not cancelled", current)
			}
			if cleanupFailure && (current.State != contract.AttemptRunning || !stepHasWork(&view.Document, binding.StepID)) {
				t.Fatal("failed cleanup hid live work", current)
			}
		})
	}
}

func TestUnreadableInputAllowsOnlyAdmittedMetadataCleanup(t *testing.T) {
	f, _, _, host, binding, attempt := triageAttemptResultFixture(t, true)
	f.store.mu.Lock()
	stored := f.store.docs[f.id]
	d := stored.Document.Delegations[binding.DelegationID]
	d.Execution.Input = []byte(`{}`)
	stored.Document.Delegations[d.ID] = d
	f.store.docs[f.id] = stored
	f.store.mu.Unlock()
	if _, err := host.Tools(context.Background(), binding); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("corrupted input admitted model tools", err)
	}
	if err := host.ValidateResult(context.Background(), binding, triageAttemptCandidate(t, attempt)); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("corrupted input admitted a role result", err)
	}
	if err := host.Cleanup(context.Background(), binding); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("ordinary caller gained metadata-only cleanup", err)
	}
	ctx := triageAttemptCleanupContext(t, f.service, time.Second)
	for _, change := range []func(*RoleBinding){
		func(b *RoleBinding) { b.DelegationID = "missing" },
		func(b *RoleBinding) { b.StepID = "missing" },
		func(b *RoleBinding) { b.PlanVersion++ },
		func(b *RoleBinding) { b.RoleID = "fuzzer" },
	} {
		wrong := binding
		change(&wrong)
		if err := host.Cleanup(ctx, wrong); !errors.Is(err, contract.ErrPermission) {
			t.Fatal("cleanup accepted foreign identity", err)
		}
	}
	metadata := binding
	metadata.Input = roles.Input{}
	if err := host.Cleanup(ctx, metadata); err != nil {
		t.Fatal("admitted metadata cleanup rejected", err)
	}
}

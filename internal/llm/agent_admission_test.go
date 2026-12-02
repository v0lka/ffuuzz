package llm

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
)

func TestAgentAdmissionBeforeEffectAndSettlementFailure(t *testing.T) {
	var calls, admissions, settlements atomic.Int32
	deny := errors.New("budget exhausted")
	settleErr := errors.New("settlement unavailable")
	caller := agentFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		writeAgentEnvelope(t, w, agentEnvelope("finish", `{"answer":"ready"}`))
	}, AgentOptions{Admit: func(ctx context.Context, req AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
		if req.ModelIdentity != "openai/fixture-local" || req.InputTokens <= 0 || req.OutputTokens != 128 {
			t.Error("unvalidated admission request", req)
		}
		if admissions.Add(1) == 1 {
			return nil, nil, deny
		}
		return ctx, func(u AgentCallUsage) error {
			settlements.Add(1)
			if !u.Attempted || u.Estimated || u.InputTokens != 35 {
				t.Error("usage lost", u)
			}
			return settleErr
		}, nil
	}})
	if _, err := caller.Call(context.Background(), agentRequest()); !errors.Is(err, deny) || calls.Load() != 0 {
		t.Fatal("denied effect dispatched", err, calls.Load())
	}
	if response, err := caller.Call(context.Background(), agentRequest()); response != nil || !errors.Is(err, settleErr) || calls.Load() != 1 || settlements.Load() != 1 {
		t.Fatal("settlement failure repeated or hidden", response, err, calls.Load())
	}
	invalid := agentRequest()
	invalid.Model = "other"
	if _, err := caller.Call(context.Background(), invalid); err == nil || admissions.Load() != 2 {
		t.Fatal("invalid preflight admitted", err)
	}
}

func TestAgentAdmissionCancellationIsProvenUnsent(t *testing.T) {
	var calls atomic.Int32
	var settled AgentCallUsage
	caller := agentFixture(t, func(w http.ResponseWriter, _ *http.Request) { calls.Add(1) }, AgentOptions{Admit: func(ctx context.Context, _ AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
		ctx, cancel := context.WithCancel(ctx)
		cancel()
		return ctx, func(u AgentCallUsage) error { settled = u; return nil }, nil
	}})
	if _, err := caller.Call(context.Background(), agentRequest()); err == nil || calls.Load() != 0 || settled.Attempted || settled.InputTokens != 0 || settled.OutputTokens != 0 {
		t.Fatal("unsent reservation not settled", err, settled)
	}
}

func TestAgentSettlesBeforeObserverPanic(t *testing.T) {
	settled := false
	caller := agentFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		writeAgentEnvelope(t, w, agentEnvelope("finish", `{"answer":"ready"}`))
	}, AgentOptions{
		Admit: func(ctx context.Context, _ AgentCallRequest) (context.Context, func(AgentCallUsage) error, error) {
			return ctx, func(AgentCallUsage) error { settled = true; return nil }, nil
		},
		UsageObserver: func(AgentCallUsage) { panic("observer fixture") },
	})
	defer func() {
		if recover() == nil || !settled {
			t.Fatal("observer panic prevented settlement")
		}
	}()
	_, _ = caller.Call(context.Background(), agentRequest())
}

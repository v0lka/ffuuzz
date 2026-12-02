package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/config"
	"ffuuzz/internal/llm"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	spark "github.com/v0lka/sp4rk/llm"
)

type agentBindingStore struct {
	contract.Store
	task       contract.Task
	request    contract.BudgetRequest
	settlement contract.BudgetSettlement
}

func (s *agentBindingStore) Get(context.Context, string) (*contract.View, error) {
	return &contract.View{Document: contract.Document{Task: s.task}}, nil
}
func (s *agentBindingStore) GetBudget(context.Context, string) (contract.BudgetView, error) {
	return contract.BudgetView{}, nil
}
func (s *agentBindingStore) ReserveBudget(_ context.Context, req contract.BudgetRequest) (contract.BudgetPermit, error) {
	s.request = req
	return contract.BudgetPermit{ID: req.ID, Fresh: true}, nil
}
func (s *agentBindingStore) SettleBudget(_ context.Context, req contract.BudgetSettlement) (contract.BudgetPermit, error) {
	s.settlement = req
	return contract.BudgetPermit{}, nil
}

func TestAutopilotAgentBindsSavedBackendAndBudget(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		if json.NewDecoder(r.Body).Decode(&in) != nil || in["model"] != "saved-model" {
			t.Error("backend choice escaped", in)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": "ready"}}}, "usage": map[string]any{"prompt_tokens": 12, "completion_tokens": 4}})
	}))
	defer server.Close()
	registry, err := llm.NewRegistry(config.LLMConfig{}, []config.LLMBackendConfig{{ID: "saved", Config: config.LLMConfig{Enabled: true, Model: "saved-model", APIKey: "fixture-key", BaseURL: server.URL + "/v1", MaxTokens: 128, Timeout: time.Second}}}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	store := &agentBindingStore{task: contract.Task{ID: uuid.NewString(), BackendID: "saved", State: contract.Planning, Revision: 1}}
	service, err := autopilot.New(store, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = service.Close(context.Background()) }()
	store.task.Epoch = service.Epoch()
	caller, err := autopilotAgent(context.Background(), service, registry, store.task.ID, llm.AgentOptions{ContextTokens: 8192})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = caller.Call(context.Background(), spark.ChatRequest{Messages: []spark.Message{{Role: "user", Content: "inspect"}}, CallPurpose: spark.CallPurposeSummarization}); err != nil {
		t.Fatal(err)
	}
	if store.request.BackendID != "saved" || store.request.TaskRevision != 1 || store.request.OutputTokens != 128 || store.request.InputTokens <= 0 || store.settlement.ID != store.request.ID || !store.settlement.Attempted || store.settlement.InputTokens != 12 {
		t.Fatal("binding lost", store.request, store.settlement)
	}
}

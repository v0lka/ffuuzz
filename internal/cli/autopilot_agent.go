package cli

import (
	"context"
	"errors"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/llm"
)

// RoleFactory uses this binding for every executor and auxiliary
// caller. It selects the saved backend and cannot accept a model-chosen profile.
func autopilotAgent(ctx context.Context, service *autopilot.TaskService, registry *llm.Registry, taskID string, options llm.AgentOptions) (*llm.AgentCaller, error) {
	view, err := service.Get(ctx, taskID)
	if err != nil {
		return nil, err
	}
	backend := view.Document.Task.BackendID
	// The immutable selected backend owns the actual window. Generic host
	// options remain fallbacks for test ports, not overrides of this profile.
	options.ContextTokens = 0
	options.Admit = func(callCtx context.Context, req llm.AgentCallRequest) (context.Context, func(llm.AgentCallUsage) error, error) {
		lease, err := service.AdmitModel(callCtx, autopilot.ModelRequest{TaskID: taskID, BackendID: backend, InputTokens: int64(req.InputTokens), OutputTokens: int64(req.OutputTokens)})
		if err != nil {
			return nil, nil, err
		}
		return lease.Context(), func(usage llm.AgentCallUsage) error {
			return lease.Complete(autopilot.ModelUsage{InputTokens: int64(usage.InputTokens), OutputTokens: int64(usage.OutputTokens), Attempted: usage.Attempted, Estimated: usage.Estimated})
		}, nil
	}
	return registry.Agent(backend, options)
}

// Capability adapters arrive in stages 6–9. Until supplied, factory creation
// fails closed; construction itself never calls a model or dispatches work.
func autopilotRoles(service *autopilot.TaskService, registry *llm.Registry, ports autopilot.RolePorts, options autopilot.RoleFactoryOptions) (*autopilot.RoleFactory, error) {
	ports.Model = func(ctx context.Context, taskID string, contextTokens int) (autopilot.RoleModel, error) {
		caller, err := autopilotAgent(ctx, service, registry, taskID, llm.AgentOptions{ContextTokens: contextTokens, RequireExplicitFinish: true})
		if err != nil {
			if errors.Is(err, llm.ErrBackendUnavailable) {
				return autopilot.RoleModel{}, contract.ErrRoleUnavailable
			}
			return autopilot.RoleModel{}, err
		}
		return autopilot.RoleModel{Caller: caller, ModelIdentity: caller.ModelIdentity(), OutputTokens: caller.OutputLimit(), ContextTokens: caller.ContextLimit()}, nil
	}
	return autopilot.NewRoleFactory(service, ports, options)
}

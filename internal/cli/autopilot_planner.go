package cli

import (
	"context"
	"errors"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/llm"
)

// Build native Planner + one shared RoleFactory without inference or target I/O.
// Production capabilities include Recon and managed HTTP Fuzzer. The selected backend
// is resolved afresh from the task for every budgeted Planner/child call.
func autopilotPlanner(service *autopilot.TaskService, registry *llm.Registry, options autopilot.PlannerOptions, capabilities ...autopilot.RolePorts) (*autopilot.Planner, error) {
	if service == nil || registry == nil {
		return nil, contract.ErrInvalid
	}
	ports, err := autopilotReconPorts(service)
	if err != nil {
		return nil, err
	}
	if len(capabilities) > 1 {
		return nil, contract.ErrInvalid
	}
	if len(capabilities) == 1 {
		ports = capabilities[0]
	}
	factory, err := autopilotRoles(service, registry, ports, autopilot.RoleFactoryOptions{ContextTokens: options.ContextTokens})
	if err != nil {
		return nil, err
	}
	model := func(ctx context.Context, taskID string, contextTokens int) (autopilot.RoleModel, error) {
		caller, err := autopilotAgent(ctx, service, registry, taskID, llm.AgentOptions{ContextTokens: contextTokens, RequireExplicitFinish: true, AllowDeferredFinish: true})
		if err != nil {
			if errors.Is(err, llm.ErrBackendUnavailable) {
				return autopilot.RoleModel{}, contract.ErrRoleUnavailable
			}
			return autopilot.RoleModel{}, err
		}
		return autopilot.RoleModel{Caller: caller, ModelIdentity: caller.ModelIdentity(), OutputTokens: caller.OutputLimit(), ContextTokens: caller.ContextLimit()}, nil
	}
	return autopilot.NewPlanner(service, factory, model, options)
}

package cli

import (
	"context"
	"encoding/json"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/recon"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/autopilotadapter"
	"github.com/google/uuid"
	"github.com/v0lka/sp4rk/tools"
)

// Capture dependencies; Workspace supplies the stable command identities.
func autopilotInputImporter(service *autopilot.TaskService, reader contract.ReconMetadataReader) autopilot.WorkspaceImport {
	return func(ctx context.Context, taskID, inventoryID, constraintsRef string, recordingIDs []string, expires time.Time) (string, error) {
		return autopilotadapter.ImportReconInputsAt(ctx, service, reader, taskID, inventoryID, constraintsRef, recordingIDs, expires)
	}
}

func canonicalReconID(value string) bool {
	u, err := uuid.Parse(value)
	return err == nil && u.String() == value
}

// autopilotReconPorts installs the real read-only adapter. Future effecting
// roles remain unavailable until their application adapters are implemented.
func autopilotReconPorts(service *autopilot.TaskService) (autopilot.RolePorts, error) {
	if service == nil {
		return autopilot.RolePorts{}, contract.ErrInvalid
	}
	host, err := recon.New(service)
	if err != nil {
		return autopilot.RolePorts{}, err
	}
	checkScope := func(ctx context.Context, taskID, frozenRef string, input roles.RoleInput) error {
		view, err := service.Get(ctx, taskID)
		if err != nil {
			return err
		}
		current := view.Document.Task.ConstraintsRef
		if !view.Document.Task.StartedAt.IsZero() {
			current = view.Document.Task.ApprovedConstraintsRef
		}
		return host.CheckScope(ctx, taskID, input, frozenRef, current)
	}
	return autopilot.RolePorts{
		Prepare: func(ctx context.Context, request autopilot.RolePreparation) (roles.RoleInput, error) {
			if request.Step.Role != "recon" {
				return roles.RoleInput{}, contract.ErrRoleUnavailable
			}
			input, err := service.ResolveStepInput(ctx, request.Task.ID, request.Plan.Version, request.Step.ID)
			if err != nil {
				return roles.RoleInput{}, err
			}
			if err := checkScope(ctx, request.Task.ID, request.Plan.ConstraintsRef, input); err != nil {
				return roles.RoleInput{}, err
			}
			return input, nil
		},
		Tools: func(ctx context.Context, binding autopilot.RoleBinding) ([]tools.Tool, error) {
			if binding.RoleID != "recon" {
				return nil, contract.ErrRoleUnavailable
			}
			if err := checkScope(ctx, binding.TaskID, binding.Input.ConstraintsRef, binding.Input.Input); err != nil {
				return nil, err
			}
			bound, err := host.Tools(ctx, binding.TaskID, binding.Input.Input)
			if err != nil {
				return nil, err
			}
			for i, tool := range bound {
				bound[i] = &reconScopedTool{Tool: tool, check: func(call context.Context) error {
					return checkScope(call, binding.TaskID, binding.Input.ConstraintsRef, binding.Input.Input)
				}}
			}
			return bound, nil
		},
		ValidateResult: func(ctx context.Context, binding autopilot.RoleBinding, result *contract.RoleResult) error {
			if binding.RoleID != "recon" {
				return contract.ErrRoleUnavailable
			}
			if err := checkScope(ctx, binding.TaskID, binding.Input.ConstraintsRef, binding.Input.Input); err != nil {
				return err
			}
			return host.ValidateResult(ctx, binding.TaskID, binding.Input.Input, result)
		},
		Cleanup: func(context.Context, autopilot.RoleBinding) error { return nil },
	}, nil
}

type reconScopedTool struct {
	tools.Tool
	check func(context.Context) error
}

func (t *reconScopedTool) Group() tools.ToolGroup { return tools.ToolGroupOf(t.Tool) }
func (t *reconScopedTool) Execute(ctx context.Context, input json.RawMessage) (tools.ToolResult, error) {
	if err := t.check(ctx); err != nil {
		return tools.ToolResult{}, err
	}
	return t.Tool.Execute(ctx, input)
}

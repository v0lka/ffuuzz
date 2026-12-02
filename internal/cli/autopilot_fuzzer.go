package cli

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/operations"
	"github.com/v0lka/sp4rk/tools"
)

func fuzzerApplicationError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if operations.PublicError(err).Code == "NOT_FOUND" {
		return contract.ErrNotFound
	}
	return contract.ErrRoleUnavailable
}

func fuzzerOperation(op *operations.Operation, err error) (autopilot.FuzzerOperation, error) {
	if err != nil {
		return autopilot.FuzzerOperation{}, fuzzerApplicationError(err)
	}
	if op == nil {
		return autopilot.FuzzerOperation{}, contract.ErrNotFound
	}
	return autopilot.FuzzerOperation{ID: op.ID, RunID: op.RunID, CampaignID: op.ResourceID, Status: op.Status, ErrorCode: op.ErrorCode}, nil
}

func attachFuzzerResource(ctx context.Context, service *autopilot.TaskService, taskID string, action contract.Action, kind, id, runID string) error {
	for i := 0; i < 8; i++ {
		view, err := service.Get(ctx, taskID)
		if err != nil {
			return err
		}
		if view.Document.Actions[action.ID].RequestKey != action.RequestKey {
			return contract.ErrPermission
		}
		_, err = service.AttachResource(ctx, autopilot.AttachResourceRequest{Command: autopilot.Command{TaskID: taskID, Key: "fuzzer-link:" + action.ID + ":" + kind, ExpectedRevision: view.Document.Task.Revision}, ActionID: action.ID, Kind: kind, ResourceID: id, RunID: runID})
		if !errors.Is(err, contract.ErrConflict) {
			return err
		}
	}
	return contract.ErrConflict
}

func decodeFuzzerDraft(raw []byte) (fuzzerCampaignDraft, error) {
	var draft fuzzerCampaignDraft
	if len(raw) > 64<<10 || json.Unmarshal(raw, &draft) != nil || draft.SchemaVersion != 1 || len(draft.Sources) == 0 || len(draft.TargetRefs) == 0 {
		return draft, contract.ErrInvalid
	}
	return draft, nil
}

func checkedFuzzerDraft(ctx context.Context, service *autopilot.TaskService, binding autopilot.RoleBinding, frozen autopilot.FuzzerFrozenDraft) (fuzzerCampaignDraft, model.FrozenCampaignInput, error) {
	draft, err := decodeFuzzerDraft(frozen.Content)
	if err != nil {
		return draft, model.FrozenCampaignInput{}, err
	}
	inventories, allowed, err := selectedFuzzerInventories(ctx, service, binding)
	if err != nil {
		return draft, model.FrozenCampaignInput{}, err
	}
	for _, ref := range frozen.OperationRefs {
		if !allowed[ref] {
			return draft, model.FrozenCampaignInput{}, contract.ErrPermission
		}
	}
	sources := []fuzzerSourceRef{}
	for _, inventory := range inventories {
		sources = append(sources, inventory.ref)
	}
	targets, setup, sessions, mask, origin, err := fuzzerSelection(inventories, frozen.OperationRefs)
	if err != nil {
		return draft, model.FrozenCampaignInput{}, err
	}
	if !reflect.DeepEqual(sources, draft.Sources) || !reflect.DeepEqual(targets, draft.TargetRefs) || !reflect.DeepEqual(setup, draft.SetupRefs) || draft.Config.Target.BaseURL != origin {
		return draft, model.FrozenCampaignInput{}, contract.ErrConflict
	}
	a, b, refs, err := boundRolePolicies(ctx, service, binding)
	if err != nil {
		return draft, model.FrozenCampaignInput{}, err
	}
	if !reflect.DeepEqual(refs, frozen.CredentialRefs) {
		return draft, model.FrozenCampaignInput{}, contract.ErrPermission
	}
	if err := authorizeFuzzerSessions(sessions, mask, a, b, refs); err != nil {
		return draft, model.FrozenCampaignInput{}, err
	}
	configRaw, _ := json.Marshal(draft.Config)
	input := model.FrozenCampaignInput{ConfigSHA256: fuzzerSHA(configRaw), SnapshotID: draft.Sources[0].ExecutionRef, SHA256: draft.Sources[0].SHA256, RecordingIDs: []string{}, Targets: mask}
	for _, session := range sessions {
		input.RecordingIDs = append(input.RecordingIDs, session.ID)
	}
	input.Read = func(read context.Context, consume func(model.RecordingSession) error) error {
		// Re-read only owned immutable snapshots immediately before preparation;
		// neither recording IDs nor a previously opened temporary file substitute.
		fresh, _, err := selectedFuzzerInventories(read, service, binding)
		if err != nil {
			return err
		}
		freshSources := []fuzzerSourceRef{}
		for _, inventory := range fresh {
			freshSources = append(freshSources, inventory.ref)
		}
		targets, setup, sessions, mask, _, err := fuzzerSelection(fresh, frozen.OperationRefs)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(freshSources, draft.Sources) || !reflect.DeepEqual(targets, draft.TargetRefs) || !reflect.DeepEqual(setup, draft.SetupRefs) {
			return contract.ErrConflict
		}
		a, b, refs, err := boundRolePolicies(read, service, binding)
		if err != nil {
			return err
		}
		if err := authorizeFuzzerSessions(sessions, mask, a, b, refs); err != nil {
			return err
		}
		for _, session := range sessions {
			if err := consume(session); err != nil {
				return err
			}
		}
		return nil
	}
	return draft, input, nil
}

func autopilotFuzzerPorts(service *autopilot.TaskService, ops *operations.Service, findings contract.RunFindingReader) (autopilot.RolePorts, error) {
	if service == nil || ops == nil || findings == nil {
		return autopilot.RolePorts{}, contract.ErrInvalid
	}
	ports := autopilot.FuzzerPorts{
		Input: func(ctx context.Context, binding autopilot.RoleBinding) (autopilot.FuzzerInputInfo, error) {
			inventories, allowed, err := selectedFuzzerInventories(ctx, service, binding)
			if err != nil {
				return autopilot.FuzzerInputInfo{}, err
			}
			info := autopilot.FuzzerInputInfo{OperationRefs: []string{}, Operations: []autopilot.FuzzerOperationInfo{}, MissingInputs: []string{}, MutationCatalog: map[string][]string{}}
			catalog := mutate.OperatorCatalog()
			for category, key := range map[string]string{"path_query": "uri", "headers": "header", "json_body": "json", "params": "param"} {
				info.MutationCatalog[category] = catalog[key]
			}
			for _, inventory := range inventories {
				for _, operation := range inventory.manifest.Operations {
					if allowed[operation.ID] && operation.Usable {
						info.OperationRefs = append(info.OperationRefs, operation.ID)
						info.Operations = append(info.Operations, autopilot.FuzzerOperationInfo{Ref: operation.ID, Origin: operation.Origin, Method: operation.Method, Path: operation.Path})
					}
				}
			}
			return info, nil
		},
		ValidateDraft: func(ctx context.Context, binding autopilot.RoleBinding, request autopilot.FuzzerDraftRequest) (autopilot.FuzzerFrozenDraft, error) {
			inventories, allowed, err := selectedFuzzerInventories(ctx, service, binding)
			if err != nil {
				return autopilot.FuzzerFrozenDraft{}, err
			}
			for _, ref := range request.OperationRefs {
				if !allowed[ref] {
					return autopilot.FuzzerFrozenDraft{}, contract.ErrPermission
				}
			}
			targets, setup, sessions, mask, origin, err := fuzzerSelection(inventories, request.OperationRefs)
			if err != nil {
				return autopilot.FuzzerFrozenDraft{}, err
			}
			a, b, refs, err := boundRolePolicies(ctx, service, binding)
			if err != nil {
				return autopilot.FuzzerFrozenDraft{}, err
			}
			if err := authorizeFuzzerSessions(sessions, mask, a, b, refs); err != nil {
				return autopilot.FuzzerFrozenDraft{}, err
			}
			cfg := model.CampaignConfig{Target: model.TargetURL{BaseURL: origin}, Limits: model.CampaignLimits{Workers: request.Workers, RPS: request.RPS, MaxTests: request.MaxTests, DurationSec: request.DurationSeconds, ReqTimeoutMs: 3000}, Mutations: model.MutationConfig{Intensity: 0.6, MaxBodyLen: 64 << 10}, Anomaly: model.AnomalyConfig{Detect5xx: true}, Triage: model.TriageConfig{ConfirmRuns: 1}}
			for _, category := range request.MutationCategories {
				switch category {
				case "path_query":
					cfg.Mutations.PathQuery = true
				case "headers":
					cfg.Mutations.Headers = true
				case "json_body":
					cfg.Mutations.JSONBody = true
				case "params":
					cfg.Mutations.Params = true
				}
			}
			if err := operations.ValidateCampaignConfig(&cfg); err != nil {
				return autopilot.FuzzerFrozenDraft{}, contract.ErrInvalid
			}
			draft := fuzzerCampaignDraft{SchemaVersion: 1, Config: cfg, Sources: []fuzzerSourceRef{}, TargetRefs: targets, SetupRefs: setup}
			for _, inventory := range inventories {
				draft.Sources = append(draft.Sources, inventory.ref)
			}
			raw, err := json.Marshal(draft)
			if err != nil || len(raw) > 64<<10 {
				return autopilot.FuzzerFrozenDraft{}, contract.ErrLimit
			}
			return autopilot.FuzzerFrozenDraft{Content: raw, OperationRefs: append([]string{}, request.OperationRefs...), CredentialRefs: refs}, nil
		},
		Create: func(ctx context.Context, binding autopilot.RoleBinding, action contract.Action, frozen autopilot.FuzzerFrozenDraft) (autopilot.FuzzerOperation, error) {
			// Retry lookup uses immutable arguments even after source expiry.
			// Only the winning preparation callback may validate and dispatch.
			draft, err := decodeFuzzerDraft(frozen.Content)
			if err != nil {
				return autopilot.FuzzerOperation{}, err
			}
			op, err := ops.SubmitFrozenCampaignCreate(ctx, operations.FrozenCampaignCreate{RequestKey: action.RequestKey, Name: "Autopilot " + binding.StepID, InputRef: draft.Sources[0].ExecutionRef, InputSHA256: fuzzerSHA(frozen.Content), Config: draft.Config}, func(job context.Context, op operations.Operation) (context.Context, error) {
				if err := service.AuthorizeTool(job, binding.TaskID, binding.DelegationID, "create_campaign"); err != nil {
					return job, err
				}
				if _, _, err := checkedFuzzerDraft(job, service, binding, frozen); err != nil {
					return job, err
				}
				if err := attachFuzzerResource(job, service, binding.TaskID, action, "operation", op.ID, ""); err != nil {
					return job, err
				}
				if err := attachFuzzerResource(job, service, binding.TaskID, action, "campaign", op.ResourceID, ""); err != nil {
					return job, err
				}
				return job, nil
			})
			return fuzzerOperation(op, err)
		},
		Start: func(ctx context.Context, binding autopilot.RoleBinding, action contract.Action, frozen autopilot.FuzzerFrozenDraft, campaignID string, before func(context.Context, string, string) (context.Context, error)) (autopilot.FuzzerOperation, error) {
			op, err := ops.SubmitBoundCampaignStart(ctx, operations.CampaignAction{CampaignID: campaignID, RequestKey: action.RequestKey}, func(job context.Context, op operations.Operation) (context.Context, error) {
				if err := service.AuthorizeTool(job, binding.TaskID, binding.DelegationID, "start_campaign"); err != nil {
					return job, err
				}
				_, input, err := checkedFuzzerDraft(job, service, binding, frozen)
				if err != nil {
					return job, err
				}
				input.CampaignID = campaignID
				job, err = before(job, op.ID, op.RunID)
				if err != nil {
					return job, err
				}
				return model.WithFrozenCampaignInput(job, input), nil
			})
			return fuzzerOperation(op, err)
		},
		Operation: func(ctx context.Context, id string) (autopilot.FuzzerOperation, error) {
			return fuzzerOperation(ops.Operation(ctx, id))
		},
		Run: func(ctx context.Context, campaignID, runID string) (autopilot.FuzzerRun, error) {
			run, err := ops.CampaignRun(ctx, campaignID, runID)
			if err != nil {
				return autopilot.FuzzerRun{}, fuzzerApplicationError(err)
			}
			if run == nil {
				return autopilot.FuzzerRun{}, contract.ErrNotFound
			}
			return autopilot.FuzzerRun{ID: run.ID, CampaignID: run.CampaignID, Status: string(run.Status), CompletionReason: run.CompletionReason, Started: run.StartedAt != nil, TestsDone: int64(run.TestsDone), FindingsN: int64(run.ObservedFindings)}, nil
		},
		Findings: func(ctx context.Context, campaignID, runID string, offset, limit int) (autopilot.FuzzerFindingPage, error) {
			refs, err := findings.RunFindingRefs(ctx, campaignID, runID, limit+1, offset)
			if err != nil {
				return autopilot.FuzzerFindingPage{}, err
			}
			more := len(refs) > limit
			if more {
				refs = refs[:limit]
			}
			return autopilot.FuzzerFindingPage{FindingRefs: refs, Offset: offset, NextOffset: offset + len(refs), More: more}, nil
		},
		Stop: func(ctx context.Context, campaignID, runID string) error {
			_, err := ops.SubmitCampaignStop(ctx, operations.CampaignAction{CampaignID: campaignID, RunID: runID})
			return fuzzerApplicationError(err)
		},
	}
	if verifier, ok := findings.(contract.RunFindingVerifier); ok {
		ports.VerifyFindingRefs = verifier.VerifyRunFindingRefs
	}
	host, err := autopilot.NewFuzzerHost(service, ports, autopilot.FuzzerOptions{PollInterval: 100 * time.Millisecond})
	if err != nil {
		return autopilot.RolePorts{}, err
	}
	return autopilot.RolePorts{Prepare: host.Prepare, Tools: host.Tools, ValidateResult: host.ValidateResult, Cleanup: host.Cleanup}, nil
}

func autopilotRolePorts(service *autopilot.TaskService, ops *operations.Service, findings contract.RunFindingReader) (autopilot.RolePorts, error) {
	reconPorts, err := autopilotReconPorts(service)
	if err != nil {
		return autopilot.RolePorts{}, err
	}
	fuzzer, err := autopilotFuzzerPorts(service, ops, findings)
	if err != nil {
		return autopilot.RolePorts{}, err
	}
	triage, err := autopilotTriagePorts(service, ops, findings)
	if err != nil {
		return autopilot.RolePorts{}, err
	}
	reporter, err := autopilotReporterPorts(service)
	if err != nil {
		return autopilot.RolePorts{}, err
	}
	selectPorts := func(role string) autopilot.RolePorts {
		if role == "fuzzer" {
			return fuzzer
		}
		if role == "triage" {
			return triage
		}
		if role == "reporter" {
			return reporter
		}
		return reconPorts
	}
	return autopilot.RolePorts{
		Prepare: func(ctx context.Context, p autopilot.RolePreparation) (roles.RoleInput, error) {
			return selectPorts(p.Step.Role).Prepare(ctx, p)
		},
		Tools: func(ctx context.Context, b autopilot.RoleBinding) ([]tools.Tool, error) {
			return selectPorts(b.RoleID).Tools(ctx, b)
		},
		ValidateResult: func(ctx context.Context, b autopilot.RoleBinding, r *contract.RoleResult) error {
			return selectPorts(b.RoleID).ValidateResult(ctx, b, r)
		},
		Cleanup: func(ctx context.Context, b autopilot.RoleBinding) error { return selectPorts(b.RoleID).Cleanup(ctx, b) },
	}, nil
}

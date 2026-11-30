package autopilot

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"reflect"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
)

type InputBinding = contract.InputBinding
type PlanStepInput = contract.PlanStepInput

type planSourceRoleError struct{}

func (*planSourceRoleError) Error() string { return "plan input producer role mismatch" }
func (*planSourceRoleError) Unwrap() error { return contract.ErrInvalid }

// SelectInputs is a trusted user command, never a model tool. Selection grants
// access only to these already persisted task-owned input snapshots.
type SelectInputsRequest struct {
	Command
	InputRefs      []string
	ConstraintsRef string
}

func (s *TaskService) SelectInputs(ctx context.Context, req SelectInputsRequest) (contract.Receipt, error) {
	return s.mutate(ctx, req.Command, "inputs_selected", struct {
		Refs        []string
		Constraints string
	}{req.InputRefs, req.ConstraintsRef}, false, func(doc *contract.Document) (string, error) {
		if !doc.Task.StartedAt.IsZero() || doc.Task.State != contract.Planning && doc.Task.State != contract.Ready && doc.Task.State != contract.WaitingUser {
			return "", contract.ErrConflict
		}
		if len(req.InputRefs) == 0 || len(req.InputRefs) > 64 || !validID(req.ConstraintsRef) {
			return "", contract.ErrInvalid
		}
		if _, err := s.loadPolicy(ctx, doc.Task.ID, req.ConstraintsRef); err != nil {
			return "", err
		}
		seen := make(map[string]bool, len(req.InputRefs))
		for _, id := range req.InputRefs {
			if !validID(id) || seen[id] {
				return "", contract.ErrInvalid
			}
			seen[id] = true
			if _, err := s.requireSnapshot(ctx, doc.Task.ID, id, "input"); err != nil {
				return "", err
			}
		}
		changed := !reflect.DeepEqual(doc.Task.InputRefs, req.InputRefs) || doc.Task.ConstraintsRef != req.ConstraintsRef
		doc.Task.InputRefs = append([]string{}, req.InputRefs...)
		doc.Task.ConstraintsRef = req.ConstraintsRef
		if changed && doc.Task.State == contract.Ready {
			doc.Task.State = contract.Planning
		}
		return doc.Task.ID, nil
	})
}

// ProposePlan accepts the model-facing strict plan contract. Legacy PutPlan
// remains available only to trusted callers for older foundation integrations.
func (s *TaskService) ProposePlan(ctx context.Context, req PutPlanRequest) (contract.Receipt, error) {
	req.Plan.InputVersion = 1
	return s.putPlan(ctx, req, func(doc *contract.Document) error {
		if err := admitPlanningIntent(doc, req.Plan, ""); err != nil {
			return err
		}
		return admitPlannerReplan(doc, req.Plan)
	})
}

func parsePlanStepInput(step contract.Step) (*contract.PlanStepInput, error) {
	if !objectJSON(step.Input, 32<<10) {
		return nil, contract.ErrInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(step.Input))
	decoder.DisallowUnknownFields()
	var input contract.PlanStepInput
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || input.InputSources == nil || len(input.InputSources) == 0 || len(input.InputSources) > 64 {
		return nil, contract.ErrInvalid
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(step.Input, &fields) != nil {
		return nil, contract.ErrInvalid
	}
	for name := range fields {
		if name != "input_sources" && name != "completion_condition" {
			return nil, contract.ErrInvalid
		}
	}
	if raw, present := fields["completion_condition"]; present {
		if step.Role != "fuzzer" || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || input.CompletionCondition != "run_terminal" && input.CompletionCondition != "run_started" {
			return nil, contract.ErrInvalid
		}
	}
	if step.Role == "fuzzer" && input.CompletionCondition == "" {
		input.CompletionCondition = "run_terminal"
	}
	seen := make(map[contract.InputBinding]bool, len(input.InputSources))
	var sources []map[string]json.RawMessage
	if json.Unmarshal(fields["input_sources"], &sources) != nil {
		return nil, contract.ErrInvalid
	}
	for i, source := range input.InputSources {
		if seen[source] || sources[i]["kind"] == nil {
			return nil, contract.ErrInvalid
		}
		seen[source] = true
		switch source.Kind {
		case "snapshot":
			if !validID(source.ID) || source.StepID != "" || len(sources[i]) != 2 || sources[i]["id"] == nil {
				return nil, contract.ErrInvalid
			}
		case "step_result":
			if !validID(source.StepID) || source.ID != "" || len(sources[i]) != 2 || sources[i]["step_id"] == nil {
				return nil, contract.ErrInvalid
			}
		default:
			return nil, contract.ErrInvalid
		}
	}
	if step.Role == "reporter" && (len(input.InputSources) != 1 || input.InputSources[0].Kind != "snapshot") {
		return nil, contract.ErrInvalid
	}
	selectedSnapshot := false
	for _, source := range input.InputSources {
		selectedSnapshot = selectedSnapshot || source.Kind == "snapshot"
		if step.Role == "triage" && source.Kind != "step_result" {
			return nil, contract.ErrInvalid
		}
	}
	if step.Role == "recon" && !selectedSnapshot {
		return nil, contract.ErrInvalid
	}
	return &input, nil
}

func (s *TaskService) validatePlannerInputs(ctx context.Context, doc *contract.Document, plan contract.Plan) error {
	if plan.InputVersion != 1 {
		return contract.ErrInvalid
	}
	ref := doc.Task.ConstraintsRef
	if !doc.Task.StartedAt.IsZero() {
		ref = doc.Task.ApprovedConstraintsRef
	}
	if plan.ConstraintsRef != ref {
		return contract.ErrPermission
	}
	return s.validatePlannedSources(ctx, doc, plan)
}

func (s *TaskService) validatePlannedSources(ctx context.Context, doc *contract.Document, plan contract.Plan) error {
	selected := make(map[string]bool, len(doc.Task.InputRefs))
	for _, id := range doc.Task.InputRefs {
		selected[id] = true
	}
	steps := make(map[string]contract.Step, len(plan.Steps))
	for _, step := range plan.Steps {
		steps[step.ID] = step
	}
	for _, step := range plan.Steps {
		input, err := parsePlanStepInput(step)
		if err != nil {
			return err
		}
		deps := make(map[string]bool, len(step.DependsOn))
		for _, dep := range step.DependsOn {
			deps[dep] = true
		}
		for _, source := range input.InputSources {
			if source.Kind == "step_result" {
				producer, exists := steps[source.StepID]
				if !exists || !deps[source.StepID] {
					return contract.ErrPermission
				}
				if step.Role == "fuzzer" && producer.Role != "recon" || step.Role == "triage" && producer.Role != "fuzzer" {
					return &planSourceRoleError{}
				}
				continue
			}
			kind := "input"
			if step.Role == "reporter" {
				kind = "report"
			} else if !selected[source.ID] {
				return contract.ErrPermission
			}
			if _, err := s.requireSnapshot(ctx, doc.Task.ID, source.ID, kind); err != nil {
				return err
			}
		}
	}
	return nil
}

// ResolveStepInput preserves the immutable planned binding while substituting
// only host-owned completed dependency identities into the prepared role input.
func (s *TaskService) ResolveStepInput(ctx context.Context, taskID string, planVersion int64, stepID string) (roles.RoleInput, error) {
	if !validID(taskID) || !validID(stepID) || planVersion < 1 {
		return roles.RoleInput{}, public(contract.ErrInvalid)
	}
	view, err := s.Get(ctx, taskID)
	if err != nil {
		return roles.RoleInput{}, err
	}
	doc := &view.Document
	if view.StopRequested || doc.Task.State.Terminal() || doc.Task.State == contract.Stopping || doc.Task.Epoch != s.epoch || !doc.Task.StartedAt.IsZero() && !doc.Task.DeadlineAt.After(time.Now()) {
		return roles.RoleInput{}, public(contract.ErrStopped)
	}
	var plan *contract.Plan
	for i := range doc.Plans {
		if doc.Plans[i].Version == planVersion {
			plan = &doc.Plans[i]
			break
		}
	}
	if plan == nil {
		return roles.RoleInput{}, public(contract.ErrNotFound)
	}
	if plan.InputVersion != 1 {
		return roles.RoleInput{}, public(contract.ErrInvalid)
	}
	var selected *contract.Step
	for i := range plan.Steps {
		if plan.Steps[i].ID == stepID {
			selected = &plan.Steps[i]
			break
		}
	}
	if selected == nil {
		return roles.RoleInput{}, public(contract.ErrNotFound)
	}
	if _, err := s.loadPolicy(ctx, taskID, plan.ConstraintsRef); err != nil {
		return roles.RoleInput{}, public(err)
	}
	if !doc.Task.StartedAt.IsZero() {
		if _, err := s.loadPolicy(ctx, taskID, doc.Task.ApprovedConstraintsRef); err != nil {
			return roles.RoleInput{}, public(err)
		}
	}
	if err := s.validatePlannedSources(ctx, doc, *plan); err != nil {
		return roles.RoleInput{}, public(err)
	}
	input, err := parsePlanStepInput(*selected)
	if err != nil {
		return roles.RoleInput{}, public(err)
	}
	resolved := roles.RoleInput{Sources: make([]roles.Source, 0, len(input.InputSources)), CompletionCondition: input.CompletionCondition}
	for _, binding := range input.InputSources {
		id := binding.ID
		if binding.Kind == "step_result" {
			d, found := findDelegation(doc, binding.StepID)
			if !found || doc.Steps[binding.StepID].Status != "completed" || d.Status != "completed" || d.Result == nil || roles.ValidateResult(doc.Steps[binding.StepID].Role, d.Result) != nil {
				return roles.RoleInput{}, public(contract.ErrConflict)
			}
			id = d.ID
		}
		resolved.Sources = append(resolved.Sources, roles.Source{Kind: binding.Kind, ID: id})
	}
	return resolved, nil
}

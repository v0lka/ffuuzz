package autopilot

import (
	"context"
	"encoding/json"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

func plannerAllowedNewRoles(mode contract.PlanningMode) []string {
	allowed := []string{}
	// Reporter consumes a source prepared by Workspace, outside ordinary model
	// planning. Legacy application plan admission still supports that role.
	for _, role := range []string{"recon", "fuzzer", "triage"} {
		if mode.AllowsNewRole(role) {
			allowed = append(allowed, role)
		}
	}
	return allowed
}

// Intent constrains only new identities. The ordinary plan validator still
// checks every retained step's identity, required obligation and dependency.
// Only the private source-bound Reporter path supplies a hostReporterID.
func admitPlanningIntent(doc *contract.Document, plan contract.Plan, hostReporterID string) error {
	if !doc.Task.PlanningMode.Valid() {
		return contract.ErrInvalid
	}
	if doc.Task.PlanningMode == contract.PlanningModeUnrestricted {
		return nil
	}
	for _, step := range plan.Steps {
		if _, exists := doc.Steps[step.ID]; exists {
			continue
		}
		if !validRole(step.Role) {
			return contract.ErrInvalid
		}
		if !doc.Task.PlanningMode.AllowsNewRole(step.Role) && (step.Role != "reporter" || step.ID != hostReporterID) {
			return contract.ErrPermission
		}
	}
	return nil
}

func workspaceReporterStep(sourceID string) contract.Step {
	input, _ := json.Marshal(contract.PlanStepInput{InputSources: []contract.InputBinding{{Kind: "snapshot", ID: sourceID}}})
	return contract.Step{
		ID:   uuid.NewSHA1(uuid.MustParse(sourceID), []byte("workspace-reporter-step")).String(),
		Role: "reporter", Objective: "Summarize the immutable task report source and return grounded priorities and recommendations",
		Input: input, DependsOn: []string{}, Required: false,
	}
}

// proposeReporterPlan is a host-only exception for one exact Reporter step.
// The report source and every retained step are checked inside ordinary plan
// admission, before the same CAS commits a version, receipt or replan spend.
func (s *TaskService) proposeReporterPlan(ctx context.Context, req PutPlanRequest, sourceID string) (contract.Receipt, error) {
	if !validID(sourceID) {
		return contract.Receipt{}, public(contract.ErrInvalid)
	}
	req.Plan.InputVersion = 1
	expected := workspaceReporterStep(sourceID)
	return s.putPlan(ctx, req, func(doc *contract.Document) error {
		accepted := currentPlan(doc)
		if accepted == nil || len(req.Plan.Steps) != len(accepted.Steps)+1 {
			return contract.ErrConflict
		}
		if _, exists := doc.Steps[expected.ID]; exists {
			return contract.ErrConflict
		}
		retained := make(map[string]contract.Step, len(accepted.Steps))
		for _, step := range accepted.Steps {
			step.Status = "pending"
			retained[step.ID] = step
		}
		seen := map[string]bool{}
		for _, step := range req.Plan.Steps {
			if seen[step.ID] || step.Status != "" && step.Status != "pending" {
				return contract.ErrConflict
			}
			seen[step.ID] = true
			step.Status = "pending"
			old, exists := retained[step.ID]
			if step.ID == expected.ID {
				old, exists = expected, true
				old.Status = "pending"
			}
			if !exists || !sameStep(old, step) {
				return contract.ErrPermission
			}
		}
		source, _, err := s.GetReportSource(ctx, doc.Task.ID, sourceID)
		if err != nil {
			return err
		}
		if source.FactsSHA256 != reportFactsSHA(*doc) || source.PlanningMode != doc.Task.PlanningMode {
			return contract.ErrConflict
		}
		if err := admitPlanningIntent(doc, req.Plan, expected.ID); err != nil {
			return err
		}
		return admitPlannerReplan(doc, req.Plan)
	})
}

// Explicit model-facing name; persistence keeps its legacy empty default.
func plannerModeName(mode contract.PlanningMode) string {
	if mode == contract.PlanningModeUnrestricted {
		return "unrestricted"
	}
	return string(mode)
}

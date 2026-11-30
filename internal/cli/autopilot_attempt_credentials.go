package cli

import (
	"context"
	"sort"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
)

// Resolve only the selected owned occurrence's frozen credential ceiling.
// ArtifactRunID may refer to a historical artifact after deduplication; it must
// never import authority from a run outside this task's selected dependencies.
func attemptCredentialRefs(ctx context.Context, service *autopilot.TaskService, record contract.ReproductionAttempt) ([]string, error) {
	view, err := service.Get(ctx, record.Owner.TaskID)
	if err != nil {
		return nil, err
	}
	doc, owner := view.Document, record.Owner
	delegation, exists := doc.Delegations[owner.DelegationID]
	step := doc.Steps[owner.StepID]
	if view.StopRequested || doc.Task.State.Terminal() || doc.Task.State == contract.Stopping || record.CancelRequested {
		return nil, contract.ErrStopped
	}
	if doc.Task.State != contract.Running && doc.Task.State != contract.WaitingUser || record.State != contract.AttemptRunning || !canonicalReconID(record.ClaimID) || owner.TaskID != doc.Task.ID || doc.Task.Epoch != record.Epoch || doc.Task.PlanVersion != owner.PlanVersion || !exists || delegation.ID != owner.DelegationID || delegation.StepID != owner.StepID || delegation.PlanVersion != owner.PlanVersion || delegation.Epoch != record.Epoch || delegation.Status != "running" || delegation.Execution == nil || delegation.Execution.RoleID != "triage" || step.ID != owner.StepID || step.Role != "triage" || step.Status != "running" {
		return nil, contract.ErrPermission
	}
	input, err := roles.ParseInput("triage", delegation.Execution.Input)
	if err != nil || fuzzerSHA(delegation.Execution.Input) != delegation.Execution.InputSHA256 || input.TaskID != owner.TaskID || input.StepID != owner.StepID || input.PlanVersion != owner.PlanVersion {
		return nil, contract.ErrPermission
	}
	binding := autopilot.RoleBinding{TaskID: owner.TaskID, DelegationID: owner.DelegationID, StepID: owner.StepID, RoleID: "triage", PlanVersion: owner.PlanVersion, Input: *input}
	sources, err := selectedTriageRuns(doc, binding)
	if err != nil {
		return nil, err
	}
	var ceiling []string
	found := false
	for _, source := range sources {
		if source.CampaignRef != record.Source.CampaignID || source.RunRef != record.Source.OccurrenceRunID {
			continue
		}
		if found {
			return nil, contract.ErrPermission
		}
		found = true
		fuzzer := doc.Delegations[source.SourceRef]
		ceiling = doc.FuzzerSteps[fuzzer.StepID].CredentialRefs
	}
	if !found || len(ceiling) > 64 {
		return nil, contract.ErrPermission
	}
	frozen, current, approved, err := boundRolePolicies(ctx, service, binding)
	if err != nil {
		return nil, err
	}
	if !frozen.AllowsTool("triage", "reproduce_finding") || !current.AllowsTool("triage", "reproduce_finding") {
		return nil, contract.ErrPermission
	}
	allowed := make(map[string]bool, len(approved))
	for _, ref := range approved {
		allowed[ref] = true
	}
	refs, seen := []string{}, map[string]bool{}
	for _, ref := range ceiling {
		if seen[ref] {
			return nil, contract.ErrPermission
		}
		seen[ref] = true
		if allowed[ref] {
			refs = append(refs, ref)
		}
	}
	sort.Strings(refs)
	return refs, nil
}

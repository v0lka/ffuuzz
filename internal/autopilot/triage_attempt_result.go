package autopilot

import (
	"context"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
)

// validateAttempts verifies journal facts only. Model interpretations never
// supply a detector verdict or create an attempt's ownership or source identity.
func (h *TriageHost) validateAttempts(ctx context.Context, binding RoleBinding, result *contract.RoleResult, data *roles.TriageData, info TriageInputInfo) error {
	if _, err := h.assertBinding(ctx, binding); err != nil {
		return err
	}
	owned, err := h.ownedAttempts(ctx, binding)
	if err != nil {
		return err
	}
	if len(data.AttemptRefs) != len(owned) {
		return contract.ErrRoleResult
	}
	allowed := make(map[string]bool, len(owned))
	for _, record := range owned {
		allowed[record.ID] = true
	}
	for _, id := range data.AttemptRefs {
		if !allowed[id] {
			return contract.ErrRoleResult
		}
		record, err := h.attempt(ctx, binding, id)
		if err != nil {
			return err
		}
		if !triageMember(data.FindingRefs, record.Source.FindingID) || !triageMember(data.EvidenceRefs, record.Source.EvidenceID) || !triageMember(info.FindingRefs, record.Source.FindingID) || !triageMember(info.RunRefs, record.Source.OccurrenceRunID) || !contract.ValidAttemptResult(record.State, record.Runs, record.Result) {
			return contract.ErrRoleResult
		}
		evidence, err := h.evidence(ctx, binding, info, record.Source.FindingID)
		if err != nil {
			return err
		}
		if evidence.EvidenceRef != record.Source.EvidenceID || !triageMember(evidence.RunRefs, record.Source.OccurrenceRunID) || evidence.ArtifactRef != record.Source.ArtifactID || evidence.ArtifactRunRef != record.Source.ArtifactRunID || evidence.ArtifactSHA256 != record.Source.ArtifactSHA256 || evidence.ArtifactSizeBytes != record.Source.ArtifactSizeBytes {
			return contract.ErrRoleResult
		}
		if result.Outcome != "ready" {
			continue
		}
		if record.State != contract.AttemptCompleted || record.Result.Verdict != "reproduced" && record.Result.Verdict != "not_reproduced" {
			return contract.ErrRoleResult
		}
		// A terminal write can precede the owner's final acknowledgement and
		// drain. Do not publish role completion while that tail is still alive.
		wait, cancel := context.WithTimeout(ctx, time.Second)
		err = h.waitAttemptExit(wait, binding.TaskID, record.ID)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return contract.ErrRoleResult
		}
		h.service.mu.Lock()
		_, pending := h.service.attemptSettlements[binding.TaskID+"/"+record.ID]
		h.service.mu.Unlock()
		if pending {
			return contract.ErrRoleResult
		}
	}
	return nil
}

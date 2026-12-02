package autopilot

import (
	"context"
	"time"

	"ffuuzz/internal/autopilot/contract"
)

// An operation may commit ownership before its submitter receives any reply.
// Recover only links already owned by this task/step; never submit a new effect.
func (h *FuzzerHost) restoreLinks(ctx context.Context, binding RoleBinding) error {
	v, state, err := h.state(ctx, binding)
	if err != nil {
		return err
	}
	for _, kind := range []string{"campaign_create", "campaign_start"} {
		if kind == "campaign_create" && state.CreateOperationID != "" || kind == "campaign_start" && state.StartOperationID != "" {
			continue
		}
		operation, campaign, run := "", "", ""
		for _, action := range v.Document.Actions {
			if action.StepID != binding.StepID || action.Kind != kind {
				continue
			}
			for _, resource := range v.Document.Resources {
				if resource.ActionID != action.ID {
					continue
				}
				switch resource.Kind {
				case "operation":
					if operation != "" && operation != resource.ResourceID {
						return contract.ErrConflict
					}
					operation = resource.ResourceID
				case "campaign":
					if campaign != "" && campaign != resource.ResourceID {
						return contract.ErrConflict
					}
					campaign = resource.ResourceID
				case "run":
					if run != "" && run != resource.RunID {
						return contract.ErrConflict
					}
					run, campaign = resource.RunID, resource.ResourceID
				}
			}
		}
		if operation == "" {
			continue
		}
		op, err := h.ports.Operation(ctx, operation)
		if err != nil {
			return err
		}
		if op.ID != operation || !validID(op.CampaignID) || campaign != "" && op.CampaignID != campaign {
			return contract.ErrConflict
		}
		campaign = op.CampaignID
		if kind == "campaign_start" {
			if !validID(op.RunID) || run != "" && run != op.RunID {
				return contract.ErrConflict
			}
			run = op.RunID
		}
		err = h.update(ctx, binding, "fuzzer-recovered:"+binding.StepID+":"+kind, struct{ Kind, Operation, Campaign, Run string }{kind, operation, campaign, run}, func(s *contract.FuzzerStep) error {
			if s.CampaignID != "" && s.CampaignID != campaign {
				return contract.ErrConflict
			}
			s.CampaignID = campaign
			if kind == "campaign_create" {
				s.CreateOperationID = operation
			} else {
				s.StartOperationID, s.RunID, s.ObservationPending = operation, run, true
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (h *FuzzerHost) waitCreate(ctx context.Context, binding RoleBinding, id string) (FuzzerOperation, error) {
	wait, cancel := context.WithTimeout(ctx, h.options.MaxWait)
	defer cancel()
	ticker := time.NewTicker(h.options.PollInterval)
	defer ticker.Stop()
	for {
		_, state, err := h.state(wait, binding)
		if err != nil {
			return FuzzerOperation{}, err
		}
		op, err := h.ports.Operation(wait, id)
		if err != nil {
			return op, err
		}
		if op.ID != id || op.CampaignID != state.CampaignID {
			return op, contract.ErrConflict
		}
		if fuzzerOperationTerminal(op.Status) {
			return op, h.settleCreate(wait, binding, op)
		}
		select {
		case <-wait.Done():
			return op, wait.Err()
		case <-ticker.C:
		}
	}
}

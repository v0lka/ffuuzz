package autopilot

import (
	"context"
	"encoding/json"
	"strconv"

	"ffuuzz/internal/autopilot/contract"
	"github.com/v0lka/sp4rk/tools"
)

// Reporting is a trusted interaction purpose, not permission to run a child.
// Workspace supplies the accepted target; the model still chooses a native
// action, and RoleFactory retains its ordinary admission and result checks.
type plannerReportingBinding struct {
	stepID, sourceID, sourceSHA, factsSHA string
	planVersion                           int64
}

func (p *Planner) bindReporting(ctx context.Context, req PlannerRequest, view *contract.View) (plannerReportingBinding, error) {
	if req.reportingStepID == "" && req.reportingSourceID == "" && req.reportingPlanVersion == 0 {
		return plannerReportingBinding{}, nil
	}
	binding := plannerReportingBinding{stepID: req.reportingStepID, sourceID: req.reportingSourceID, planVersion: req.reportingPlanVersion}
	if err := binding.checkView(view); err != nil {
		return plannerReportingBinding{}, err
	}
	source, snapshot, err := p.service.GetReportSource(ctx, req.TaskID, binding.sourceID)
	if err != nil {
		return plannerReportingBinding{}, err
	}
	binding.sourceSHA, binding.factsSHA = snapshot.SHA256, source.FactsSHA256
	if binding.factsSHA != reportFactsSHA(view.Document) {
		return plannerReportingBinding{}, contract.ErrConflict
	}
	return binding, nil
}

func (b plannerReportingBinding) checkView(view *contract.View) error {
	if b.stepID == "" && b.sourceID == "" && b.planVersion == 0 {
		return nil
	}
	if !validID(b.stepID) || !validID(b.sourceID) || b.planVersion < 1 || b.planVersion > contract.MaxPlans || view == nil {
		return contract.ErrInvalid
	}
	if view.StopRequested || view.Document.Task.State.Terminal() || view.Document.Task.State == contract.Stopping {
		return contract.ErrStopped
	}
	if view.Document.Task.StartedAt.IsZero() {
		return contract.ErrPermission
	}
	if view.Document.Task.State != contract.Running {
		return contract.ErrConflict
	}
	if view.Document.Task.PlanVersion != b.planVersion {
		return contract.ErrConflict
	}
	step, exists := view.Document.Steps[b.stepID]
	if !exists || step.ID != b.stepID || step.Role != "reporter" || obligationSuperseded(&view.Document, b.stepID) {
		return contract.ErrConflict
	}
	input, err := parsePlanStepInput(step)
	if err != nil || len(input.InputSources) != 1 || input.InputSources[0].Kind != "snapshot" || input.InputSources[0].ID != b.sourceID {
		return contract.ErrConflict
	}
	for _, plan := range view.Document.Plans {
		if plan.Version != view.Document.Task.PlanVersion || plan.InputVersion != 1 {
			continue
		}
		for _, accepted := range plan.Steps {
			if accepted.ID == b.stepID {
				accepted.Status, step.Status = "pending", "pending"
				if sameStep(accepted, step) {
					return nil
				}
			}
		}
	}
	return contract.ErrConflict
}

func (b plannerReportingBinding) check(ctx context.Context, service *TaskService, view *contract.View) error {
	if b.stepID == "" && b.sourceID == "" && b.planVersion == 0 {
		return nil
	}
	if err := b.checkView(view); err != nil {
		return err
	}
	snapshot, err := service.requireSnapshot(ctx, view.Document.Task.ID, b.sourceID, "report")
	if err != nil {
		return err
	}
	if snapshot.SHA256 != b.sourceSHA || b.factsSHA != reportFactsSHA(view.Document) {
		return contract.ErrConflict
	}
	return nil
}

func (b plannerReportingBinding) finishAllowed(ctx context.Context, service *TaskService, taskID string) (bool, error) {
	view, err := service.Get(ctx, taskID)
	if err != nil {
		return false, err
	}
	if err := b.check(ctx, service, view); err != nil {
		return false, err
	}
	return b.settled(&view.Document), nil
}

func (b plannerReportingBinding) settled(doc *contract.Document) bool {
	d, exists := findDelegation(doc, b.stepID)
	return exists && d.Status != "running" && !d.CleanupPending
}

// A reporting interaction can delegate only its verified accepted target at
// the bound plan version. Plan writing belongs to ordinary execution, not the
// frozen reporting phase. The model still chooses a native read, question,
// delegation, Stop or finish; the host substitutes no action or arguments.
func (b plannerReportingBinding) tools(catalog []tools.Tool) []tools.Tool {
	if b.stepID == "" {
		return catalog
	}
	selected := make([]tools.Tool, 0, len(catalog))
	for _, tool := range catalog {
		if tool.Name() == "propose_plan" || tool.Name() == "inspect_inputs" {
			continue
		}
		if tool.Name() == "get_step_result" {
			schema := `{"type":"object","properties":{"step_id":` + plannerBoundIDSchema([]string{b.stepID}) + `},"required":["step_id"],"additionalProperties":false}`
			tool = plannerBoundTool{Tool: tool, schema: json.RawMessage(schema), description: "Observe only this reporting interaction's assigned Reporter result; finish after it settles."}
		}
		if tool.Name() == "delegate_role" {
			schema := `{"type":"object","properties":{"plan_version":{"type":"integer","minimum":1,"maximum":4,"enum":[` + strconv.FormatInt(b.planVersion, 10) + `]},"step_id":` + plannerBoundIDSchema([]string{b.stepID}) + `},"required":["plan_version","step_id"],"additionalProperties":false}`
			tool = plannerBoundTool{Tool: tool, schema: json.RawMessage(schema), description: "Run the accepted Reporter using this tool's exact step_id and plan_version choices."}
		}
		selected = append(selected, tool)
	}
	return selected
}

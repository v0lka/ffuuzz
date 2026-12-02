package autopilot

import (
	"ffuuzz/internal/autopilot/contract"
	"github.com/v0lka/sp4rk/tools"
	"sort"
)

// ExecutionAllowed describes the delegation phase only. Individual role tools,
// target requests, ownership and budgets retain their authoritative checks.
type plannerPhaseProjection struct {
	Phase            string `json:"phase"`
	StartApproved    bool   `json:"start_approved"`
	ExecutionAllowed bool   `json:"execution_allowed"`
}

func projectPlannerPhase(view *contract.View) plannerPhaseProjection {
	task := view.Document.Task
	started := !task.StartedAt.IsZero()
	phase := string(task.State)
	if !started && task.State == contract.Ready {
		phase = "awaiting_user_start"
	} else if started && task.State == contract.Running {
		phase = "executing"
	}
	return plannerPhaseProjection{Phase: phase, StartApproved: started, ExecutionAllowed: started && task.State == contract.Running && !view.StopRequested}
}

// PlanningOnly is an admission fence for a particular command, not the task's
// phase: user messages and answers may also wake pre-Start interactions.
func (p *Planner) phaseTools(taskID, turn, claim string, view *contract.View) []tools.Tool {
	return p.phaseToolsPrepared(taskID, turn, claim, view, nil)
}

func (p *Planner) phaseToolsPrepared(taskID, turn, claim string, view *contract.View, preparation *plannerPreparation, reporting ...plannerReportingBinding) []tools.Tool {
	catalog := bindPlannerTools(view).tools(p.toolsPrepared(taskID, turn, claim, preparation))
	if !view.Document.Task.StartedAt.IsZero() {
		priority := map[string]int{"delegate_role": 0, "get_step_result": 1, "get_task_context": 2, "ask_user": 3, "inspect_inputs": 4, "propose_plan": 5, "request_task_stop": 6}
		for i, tool := range catalog {
			description := ""
			switch tool.Name() {
			case "delegate_role":
				description = "Run an accepted candidate: copy execution_context.current_plan_version and candidate_steps.id."
			case "propose_plan":
				description = "To execute pending work use delegate_role. " + tool.Description()
			}
			if description != "" {
				catalog[i] = plannerBoundTool{Tool: tool, schema: tool.InputSchema(), description: description}
			}
		}
		if len(reporting) > 0 {
			catalog = reporting[0].tools(catalog)
		}
		sort.SliceStable(catalog, func(i, j int) bool { return priority[catalog[i].Name()] < priority[catalog[j].Name()] })
		return catalog
	}
	selected := catalog[:0]
	for _, tool := range catalog {
		if tool.Name() != "delegate_role" && tool.Name() != "get_step_result" {
			selected = append(selected, tool)
		}
	}
	return selected
}

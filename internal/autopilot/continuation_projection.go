package autopilot

import (
	"time"

	"ffuuzz/internal/autopilot/contract"
)

func (w *Workspace) continuationOption(doc *contract.Document, stepID string, stopped bool) *contract.AutopilotContinuationOption {
	step := doc.Steps[stepID]
	d, exists := findDelegation(doc, stepID)
	if !exists || !step.Required || step.Role == "reporter" || d.Status != "needs_input" || stepContinued(doc, stepID) || obligationSuperseded(doc, stepID) {
		return nil
	}
	option := &contract.AutopilotContinuationOption{DelegationID: d.ID, QuestionIDs: []string{}, AnswerIDs: []string{}, RequiresEffectsAcknowledgement: continuationPreviousEffects(doc, stepID)}
	if stopped || doc.Task.State.Terminal() || doc.Task.State == contract.Stopping {
		option.Blocker = "STOPPED"
		return option
	}
	questions, answers, known := continuationQuestions(doc, d)
	for _, q := range questions {
		option.QuestionIDs = append(option.QuestionIDs, q.ID)
	}
	for _, a := range answers {
		option.AnswerIDs = append(option.AnswerIDs, a.ID)
	}
	if !known {
		option.Blocker = "INPUTS_UNAVAILABLE"
		return option
	}
	if len(answers) != len(questions) || unansweredQuestions(doc) != 0 {
		option.Blocker = "WAITING_ANSWERS"
		return option
	}
	affected, err := continuationGraph(doc, stepID)
	if err != nil {
		option.Blocker = "INPUTS_UNAVAILABLE"
		return option
	}
	option.AffectedSteps = len(affected)
	if len(doc.Steps)+len(affected) > contract.MaxSteps || len(bindPlannerSteps(&contract.View{Document: *doc}).NewIDs) < len(affected) || len(doc.Plans) >= contract.MaxPlans || doc.Task.Usage.Replans >= doc.Task.Limits.Replans || doc.Task.Usage.ChildLaunches >= doc.Task.Limits.ChildLaunches || doc.Task.Usage.ModelCalls >= doc.Task.Limits.ModelCalls || !doc.Task.DeadlineAt.After(time.Now()) {
		option.Blocker = "LIMIT"
		return option
	}
	// Eligibility is a durable projection. Collector exit alone has no new
	// revision/event, so do not permanently disable a button from an ephemeral
	// pre-exit read. ContinueStep rechecks real collector/budget quiescence.
	if workspacePlannerActive(doc) || workspaceOwnedWorkActive(doc) || hasUnknownWork(doc) {
		option.Blocker = "WORK_PENDING"
		return option
	}
	option.Ready = doc.Task.State == contract.WaitingUser
	if !option.Ready {
		option.Blocker = "WORK_PENDING"
	}
	return option
}

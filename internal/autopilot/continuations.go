package autopilot

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
)

type ContinueStepRequest struct {
	Command
	StepID, DelegationID       string
	AnswerIDs                  []string
	AcknowledgePreviousEffects bool
}

func currentPlan(doc *contract.Document) *contract.Plan {
	for i := range doc.Plans {
		if doc.Plans[i].Version == doc.Task.PlanVersion {
			return &doc.Plans[i]
		}
	}
	return nil
}

// Cloning the pending descendant graph preserves all literal dependency/source
// checks. No accepted descendant work can be copied into another execution.
func continuationGraph(doc *contract.Document, stepID string) ([]contract.Step, error) {
	plan := currentPlan(doc)
	if plan == nil || plan.InputVersion != 1 {
		return nil, contract.ErrConflict
	}
	root, ok := doc.Steps[stepID]
	if !ok || !root.Required || root.Role == "reporter" || root.Status != "needs_input" || stepContinued(doc, stepID) || obligationSuperseded(doc, stepID) {
		return nil, contract.ErrConflict
	}
	found := false
	selected := map[string]bool{stepID: true}
	for _, s := range plan.Steps {
		found = found || s.ID == stepID
	}
	if !found {
		return nil, contract.ErrConflict
	}
	for range contract.MaxSteps {
		changed := false
		for _, s := range plan.Steps {
			if selected[s.ID] {
				continue
			}
			for _, dep := range s.DependsOn {
				if selected[dep] {
					selected[s.ID] = true
					changed = true
					break
				}
			}
		}
		if !changed {
			break
		}
	}
	steps := []contract.Step{}
	for _, planned := range plan.Steps {
		if !selected[planned.ID] {
			continue
		}
		s := doc.Steps[planned.ID]
		if s.ID != stepID {
			if s.Status != "pending" || stepContinued(doc, s.ID) || obligationSuperseded(doc, s.ID) {
				return nil, contract.ErrConflict
			}
			if _, exists := findDelegation(doc, s.ID); exists {
				return nil, contract.ErrConflict
			}
			for _, a := range doc.Actions {
				if a.StepID == s.ID {
					return nil, contract.ErrConflict
				}
			}
		}
		if _, err := parsePlanStepInput(s); err != nil {
			return nil, err
		}
		steps = append(steps, s)
	}
	return steps, nil
}

func continuationPreviousEffects(doc *contract.Document, stepID string) bool {
	for _, a := range doc.Actions {
		if a.StepID == stepID {
			return true
		}
	}
	return false
}

func pendingRequiredContinuation(doc *contract.Document) bool {
	plan := currentPlan(doc)
	if plan == nil || plan.InputVersion != 1 {
		return false
	}
	for _, d := range doc.Delegations {
		step := doc.Steps[d.StepID]
		if !step.Required || step.Role == "reporter" || d.Status != "needs_input" || stepContinued(doc, step.ID) || obligationSuperseded(doc, step.ID) {
			continue
		}
		if q, _, known := continuationQuestions(doc, d); known && len(q) > 0 {
			return true
		}
	}
	return false
}

func (s *TaskService) ContinueStep(ctx context.Context, req ContinueStepRequest) (contract.Receipt, error) {
	semantics := struct {
		Step, Delegation string
		Answers          []string
		Effects          bool
	}{req.StepID, req.DelegationID, req.AnswerIDs, req.AcknowledgePreviousEffects}
	return s.mutate(ctx, req.Command, "step_continued", semantics, false, func(doc *contract.Document) (string, error) {
		if !validID(req.StepID) || !validID(req.DelegationID) || req.AnswerIDs == nil || len(req.AnswerIDs) == 0 || len(req.AnswerIDs) > 8 {
			return "", contract.ErrInvalid
		}
		for _, c := range doc.Continuations {
			if c.StepID == req.StepID && c.DelegationID == req.DelegationID {
				if !continuationRecordValid(doc, c) || !slices.Equal(c.AnswerIDs, req.AnswerIDs) || c.PreviousEffectsAcknowledged != req.AcknowledgePreviousEffects {
					return "", contract.ErrConflict
				}
				return c.Replacements[c.StepID], nil
			}
		}
		if doc.Task.State != contract.WaitingUser || doc.Task.StartedAt.IsZero() || doc.ReportSeal != nil || unansweredQuestions(doc) != 0 {
			return "", contract.ErrConflict
		}
		if !doc.Task.DeadlineAt.After(time.Now()) {
			return "", contract.ErrBudget
		}
		d, found := doc.Delegations[req.DelegationID]
		if !found || d.StepID != req.StepID || d.Status != "needs_input" || roles.ValidateResult(doc.Steps[req.StepID].Role, d.Result) != nil {
			return "", contract.ErrConflict
		}
		questions, answers, known := continuationQuestions(doc, d)
		if !known || len(answers) != len(questions) || len(answers) != len(req.AnswerIDs) {
			return "", contract.ErrConflict
		}
		for i, a := range answers {
			if req.AnswerIDs[i] != a.ID {
				return "", contract.ErrConflict
			}
		}
		if err := s.reportQuiescent(ctx, doc); err != nil {
			return "", err
		}
		if continuationPreviousEffects(doc, req.StepID) && !req.AcknowledgePreviousEffects {
			return "", contract.ErrPermission
		}
		affected, err := continuationGraph(doc, req.StepID)
		if err != nil {
			return "", err
		}
		ids := bindPlannerSteps(&contract.View{Document: *doc}).NewIDs
		if len(ids) < len(affected) || len(doc.Steps)+len(affected) > contract.MaxSteps || len(doc.Plans) >= contract.MaxPlans || doc.Task.PlanVersion >= contract.MaxPlans || doc.Task.Usage.Replans >= doc.Task.Limits.Replans || len(doc.Continuations) >= contract.MaxSteps {
			return "", contract.ErrLimit
		}
		if doc.Task.Usage.ChildLaunches >= doc.Task.Limits.ChildLaunches || doc.Task.Usage.ModelCalls >= doc.Task.Limits.ModelCalls {
			return "", contract.ErrBudget
		}
		c := contract.StepContinuation{ID: uuid.NewSHA1(uuid.MustParse(doc.Task.ID), []byte("continue/"+req.Key)).String(), StepID: req.StepID, DelegationID: req.DelegationID, PlanVersion: doc.Task.PlanVersion + 1, GoalVersion: doc.Task.GoalVersion, ConstraintsRef: doc.Task.ApprovedConstraintsRef, QuestionIDs: []string{}, AnswerIDs: slices.Clone(req.AnswerIDs), Replacements: map[string]string{}, PreviousEffectsAcknowledged: req.AcknowledgePreviousEffects, At: time.Now().UTC(), Seq: doc.LastSeq + 1}
		for _, q := range questions {
			c.QuestionIDs = append(c.QuestionIDs, q.ID)
		}
		for i, old := range affected {
			c.Replacements[old.ID] = ids[i]
		}
		plan := *currentPlan(doc)
		plan.Version = c.PlanVersion
		plan.Steps = make([]contract.Step, 0, len(currentPlan(doc).Steps))
		for _, old := range currentPlan(doc).Steps {
			old = doc.Steps[old.ID]
			old.Status = ""
			if next := c.Replacements[old.ID]; next != "" {
				originalID := old.ID
				old, err = continuationClone(old, next, c.Replacements)
				if err != nil {
					return "", err
				}
				if err := preflightContinuationInput(doc, c, originalID, old); err != nil {
					return "", err
				}
			}
			plan.Steps = append(plan.Steps, old)
		}
		if err := validateContinuationPlan(plan, doc, c.Replacements); err != nil {
			return "", err
		}
		if err := s.validatePlannerInputs(ctx, doc, plan); err != nil {
			return "", err
		}
		if doc.Continuations == nil {
			doc.Continuations = map[string]contract.StepContinuation{}
		}
		doc.Continuations[c.ID] = c
		for i := range plan.Steps {
			plan.Steps[i].Status = "pending"
			if _, exists := doc.Steps[plan.Steps[i].ID]; !exists {
				doc.Steps[plan.Steps[i].ID] = plan.Steps[i]
			}
		}
		doc.Plans = append(doc.Plans, plan)
		doc.Task.PlanVersion = plan.Version
		doc.Task.ConstraintsRef = plan.ConstraintsRef
		doc.Task.Usage.Replans++
		doc.Task.State = contract.Running
		return c.Replacements[c.StepID], nil
	})
}

func preflightContinuationInput(doc *contract.Document, c contract.StepContinuation, oldID string, step contract.Step) error {
	previous, err := continuationInput(doc, oldID)
	if err != nil {
		return err
	}
	context := &roles.ContinuationInput{ID: c.ID, PredecessorStepID: oldID, QuestionDelegationID: c.DelegationID, Clarifications: []roles.Clarification{}}
	if previous != nil {
		context.Clarifications = append(context.Clarifications, previous.Clarifications...)
	}
	questions, answers, known := continuationQuestions(doc, doc.Delegations[c.DelegationID])
	if !known || len(questions) != len(answers) {
		return contract.ErrConflict
	}
	for i, q := range questions {
		context.Clarifications = append(context.Clarifications, roles.Clarification{OriginDelegationID: c.DelegationID, QuestionID: q.ID, AnswerID: answers[i].ID, Question: q.Text, Answer: answers[i].Text})
	}
	planned, err := parsePlanStepInput(step)
	if err != nil {
		return err
	}
	input := roles.Input{SchemaVersion: 1, TaskID: doc.Task.ID, StepID: step.ID, PlanVersion: c.PlanVersion, RoleID: step.Role, Objective: step.Objective, ConstraintsRef: c.ConstraintsRef, Input: roles.RoleInput{Sources: []roles.Source{}, CompletionCondition: planned.CompletionCondition}, Continuation: context}
	input.TaskGoal = doc.Task.Goal
	// Future dependency identities have exactly the same canonical byte length
	// as their eventual Delegation IDs. This is size preflight, not resolution.
	for _, source := range planned.InputSources {
		id := source.ID
		if source.Kind == "step_result" {
			id = source.StepID
		}
		input.Input.Sources = append(input.Input.Sources, roles.Source{Kind: source.Kind, ID: id})
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return contract.ErrInvalid
	}
	if _, err := roles.ParseInput(step.Role, raw); err != nil {
		return contract.ErrLimit
	}
	return nil
}

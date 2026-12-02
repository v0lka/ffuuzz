package autopilot

import (
	"encoding/json"
	"reflect"
	"slices"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
)

func continuationQuestions(doc *contract.Document, d contract.Delegation) ([]contract.Message, []contract.Message, bool) {
	if d.Result == nil || d.Status != "needs_input" || d.Result.Outcome != "needs_input" || len(d.Result.Questions) == 0 {
		return nil, nil, false
	}
	questions, answers := []contract.Message{}, []contract.Message{}
	for _, m := range doc.Messages {
		if m.Kind == "question" && m.OriginDelegationID == d.ID {
			questions = append(questions, m)
		}
	}
	if len(questions) != len(d.Result.Questions) {
		return nil, nil, false
	}
	for i, q := range questions {
		if !validID(q.ID) || q.Text != d.Result.Questions[i] {
			return nil, nil, false
		}
		found := false
		for _, a := range doc.Messages {
			if a.Kind == "answer" && a.QuestionID == q.ID {
				if found || !validID(a.ID) {
					return nil, nil, false
				}
				found = true
				answers = append(answers, a)
			}
		}
	}
	return questions, answers, true
}

func continuationRecordValid(doc *contract.Document, c contract.StepContinuation) bool {
	if doc == nil || !validID(c.ID) || !validID(c.StepID) || !validID(c.DelegationID) || c.PlanVersion < 2 || c.PlanVersion > contract.MaxPlans || c.GoalVersion < 1 || !validID(c.ConstraintsRef) || len(c.Replacements) == 0 || len(c.Replacements) > contract.MaxSteps || c.At.IsZero() || c.Seq < 1 {
		return false
	}
	if stored, exists := doc.Continuations[c.ID]; !exists || !reflect.DeepEqual(stored, c) {
		return false
	}
	d, ok := doc.Delegations[c.DelegationID]
	step, exists := doc.Steps[c.StepID]
	if !ok || !exists || d.StepID != c.StepID || !step.Required || step.Role == "reporter" || step.Status != "needs_input" || d.PlanVersion >= c.PlanVersion || roles.ValidateResult(step.Role, d.Result) != nil || continuationPreviousEffects(doc, c.StepID) && !c.PreviousEffectsAcknowledged {
		return false
	}
	questions, answers, known := continuationQuestions(doc, d)
	if !known || len(answers) != len(questions) || len(c.QuestionIDs) != len(questions) || len(c.AnswerIDs) != len(answers) {
		return false
	}
	for i, q := range questions {
		if c.QuestionIDs[i] != q.ID || c.AnswerIDs[i] != answers[i].ID {
			return false
		}
	}
	var plan, previous *contract.Plan
	for i := range doc.Plans {
		if doc.Plans[i].Version == c.PlanVersion {
			plan = &doc.Plans[i]
		}
		if doc.Plans[i].Version == c.PlanVersion-1 {
			previous = &doc.Plans[i]
		}
	}
	if previous == nil || previous.InputVersion != 1 || previous.ConstraintsRef != c.ConstraintsRef {
		return false
	}
	confirmed := false
	for _, receipt := range doc.Receipts {
		if receipt.Kind == "step_continued" && receipt.Seq == c.Seq && receipt.TaskID == doc.Task.ID && receipt.EntityID == c.Replacements[c.StepID] {
			confirmed = true
		}
	}
	if !confirmed {
		return false
	}
	if plan == nil || plan.InputVersion != 1 || plan.ConstraintsRef != c.ConstraintsRef || c.Replacements[c.StepID] == "" || len(plan.Steps) != len(previous.Steps) {
		return false
	}
	closure := map[string]bool{c.StepID: true}
	for range contract.MaxSteps {
		changed := false
		for _, old := range previous.Steps {
			if closure[old.ID] {
				continue
			}
			for _, dep := range old.DependsOn {
				if closure[dep] {
					closure[old.ID] = true
					changed = true
					break
				}
			}
		}
		if !changed {
			break
		}
	}
	if len(closure) != len(c.Replacements) {
		return false
	}
	for i, old := range previous.Steps {
		if next := c.Replacements[old.ID]; next != "" {
			if !closure[old.ID] {
				return false
			}
			var err error
			old, err = continuationClone(old, next, c.Replacements)
			if err != nil {
				return false
			}
		}
		accepted := plan.Steps[i]
		old.Status, accepted.Status = "pending", "pending"
		if !sameStep(old, accepted) {
			return false
		}
	}
	seen := map[string]bool{}
	for oldID, newID := range c.Replacements {
		old, oldOK := doc.Steps[oldID]
		next, nextOK := doc.Steps[newID]
		if !oldOK || !nextOK || !validID(oldID) || !validID(newID) || oldID == newID || seen[newID] || c.Replacements[newID] != "" || firstStepPlan(doc, newID) != c.PlanVersion || firstStepPlan(doc, oldID) >= c.PlanVersion {
			return false
		}
		if oldID != c.StepID {
			if old.Status != "pending" || continuationPreviousEffects(doc, oldID) {
				return false
			}
			if _, found := findDelegation(doc, oldID); found {
				return false
			}
		}
		seen[newID] = true
		clone, err := continuationClone(old, newID, c.Replacements)
		if err != nil {
			return false
		}
		clone.Status, next.Status = "pending", "pending"
		if !sameStep(clone, next) {
			return false
		}
		found := false
		for _, accepted := range plan.Steps {
			if accepted.ID == newID {
				accepted.Status = "pending"
				found = sameStep(clone, accepted)
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func firstStepPlan(doc *contract.Document, stepID string) int64 {
	first := int64(contract.MaxPlans + 1)
	for _, plan := range doc.Plans {
		for _, step := range plan.Steps {
			if step.ID == stepID && plan.Version < first {
				first = plan.Version
			}
		}
	}
	return first
}

// A record is authority only after its exact forward mapping, question/answer
// provenance and accepted isomorphic plan have been verified. Conflicting maps
// fail closed rather than choosing whichever map iteration happens first.
func continuationSuccessor(doc *contract.Document, stepID string) (string, bool) {
	if doc == nil {
		return "", false
	}
	next := ""
	for _, c := range doc.Continuations {
		id, found := c.Replacements[stepID]
		if !found {
			continue
		}
		if next != "" || !continuationRecordValid(doc, c) {
			return "", false
		}
		next = id
	}
	return next, next != ""
}

func stepContinued(doc *contract.Document, stepID string) bool {
	_, ok := continuationSuccessor(doc, stepID)
	return ok
}

func continuationCovered(doc *contract.Document, stepID string) bool {
	seen := map[string]bool{}
	continued := false
	for range contract.MaxSteps {
		if seen[stepID] {
			return false
		}
		seen[stepID] = true
		if next, ok := continuationSuccessor(doc, stepID); ok {
			stepID = next
			continued = true
			continue
		}
		step, ok := doc.Steps[stepID]
		d, found := findDelegation(doc, stepID)
		return continued && ok && found && step.Status == "completed" && d.Status == "completed" && d.Result != nil && d.Result.Outcome == "ready" && roles.ValidateResult(step.Role, d.Result) == nil && !d.CleanupPending
	}
	return false
}

func continuationClone(old contract.Step, id string, replacements map[string]string) (contract.Step, error) {
	input, err := parsePlanStepInput(old)
	if err != nil {
		return contract.Step{}, err
	}
	for i, source := range input.InputSources {
		if source.Kind == "step_result" {
			if next := replacements[source.StepID]; next != "" {
				input.InputSources[i].StepID = next
			}
		}
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return contract.Step{}, contract.ErrInvalid
	}
	old.ID, old.Status, old.Input = id, "", raw
	old.DependsOn = slices.Clone(old.DependsOn)
	for i, dep := range old.DependsOn {
		if next := replacements[dep]; next != "" {
			old.DependsOn[i] = next
		}
	}
	return old, nil
}

func continuationInput(doc *contract.Document, stepID string) (*roles.ContinuationInput, error) {
	var chain []contract.StepContinuation
	predecessor := ""
	seen := map[string]bool{}
	for range contract.MaxSteps {
		if seen[stepID] {
			return nil, contract.ErrConflict
		}
		seen[stepID] = true
		var matched *contract.StepContinuation
		oldID := ""
		for _, c := range doc.Continuations {
			for old, next := range c.Replacements {
				if next == stepID {
					if matched != nil || !continuationRecordValid(doc, c) {
						return nil, contract.ErrConflict
					}
					copy := c
					matched = &copy
					oldID = old
				}
			}
		}
		if matched == nil {
			break
		}
		if predecessor == "" {
			predecessor = oldID
		}
		chain = append(chain, *matched)
		stepID = oldID
	}
	if len(chain) == 0 {
		return nil, nil
	}
	latest := chain[0]
	value := &roles.ContinuationInput{ID: latest.ID, PredecessorStepID: predecessor, QuestionDelegationID: latest.DelegationID, Clarifications: []roles.Clarification{}}
	for i := len(chain) - 1; i >= 0; i-- {
		c := chain[i]
		questions, answers, known := continuationQuestions(doc, doc.Delegations[c.DelegationID])
		if !known || len(questions) != len(answers) {
			return nil, contract.ErrConflict
		}
		for n, q := range questions {
			value.Clarifications = append(value.Clarifications, roles.Clarification{OriginDelegationID: c.DelegationID, QuestionID: q.ID, AnswerID: answers[n].ID, Question: q.Text, Answer: answers[n].Text})
		}
	}
	return value, nil
}

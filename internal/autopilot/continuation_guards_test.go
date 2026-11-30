package autopilot

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
)

func continuedReady(t *testing.T) (fixture, string, contract.StepContinuation) {
	t.Helper()
	f, old := continuationFixture(t, false)
	continuationAsk(t, f, old)
	r, err := f.service.ContinueStep(context.Background(), continuationAnswer(t, f, old))
	if err != nil {
		t.Fatal(err)
	}
	d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("trusted-ready-child"), PlanVersion: 2, StepID: r.EntityID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("trusted-ready-result"), DelegationID: d.EntityID, Status: "completed", Result: reportServiceReconResult(t)}); err != nil {
		t.Fatal(err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	for _, record := range view.Document.Continuations {
		return f, d.EntityID, record
	}
	t.Fatal("missing accepted continuation")
	return fixture{}, "", contract.StepContinuation{}
}

func TestContinuationAuthorityRequiresExactAcceptedGraphAndAnswerProvenance(t *testing.T) {
	f, leaf, record := continuedReady(t)
	view, _ := f.service.Get(context.Background(), f.id)
	if !continuationCovered(&view.Document, record.StepID) {
		t.Fatal("real typed ready successor does not cover obligation")
	}
	for _, fault := range []string{"missing_receipt", "wrong_answer", "wrong_question", "map_key", "self_edge", "new_goal", "clone_objective", "plan_objective", "unready_leaf", "cleanup_pending"} {
		t.Run(fault, func(t *testing.T) {
			doc := copyJSON(view.Document)
			c := doc.Continuations[record.ID]
			switch fault {
			case "missing_receipt":
				for key, receipt := range doc.Receipts {
					if receipt.Seq == c.Seq {
						delete(doc.Receipts, key)
					}
				}
			case "wrong_answer":
				c.AnswerIDs[0] = uuid.NewString()
			case "wrong_question":
				for i := range doc.Messages {
					if doc.Messages[i].ID == c.QuestionIDs[0] {
						doc.Messages[i].OriginDelegationID = uuid.NewString()
					}
				}
			case "map_key":
				delete(doc.Continuations, record.ID)
				doc.Continuations[uuid.NewString()] = c
			case "self_edge":
				c.Replacements[c.StepID] = c.StepID
			case "new_goal":
				c.GoalVersion = 0
			case "clone_objective":
				step := doc.Steps[c.Replacements[c.StepID]]
				step.Objective = "A model cannot broaden this authority"
				doc.Steps[step.ID] = step
			case "plan_objective":
				doc.Plans[1].Steps[0].Objective = "A different accepted graph"
			case "unready_leaf", "cleanup_pending":
				d := doc.Delegations[leaf]
				if fault == "unready_leaf" {
					d.Result.Outcome = "partial"
				} else {
					d.CleanupPending = true
				}
				doc.Delegations[leaf] = d
			}
			if fault != "map_key" {
				doc.Continuations[c.ID] = c
			}
			if continuationCovered(&doc, record.StepID) {
				t.Fatal("invalid history waived required work")
			}
		})
	}
}

func TestPlanCannotReadmitContinuedPredecessorOrDependency(t *testing.T) {
	f, d := continuationFixture(t, true)
	continuationAsk(t, f, d)
	if _, err := f.service.ContinueStep(context.Background(), continuationAnswer(t, f, d)); err != nil {
		t.Fatal(err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	for _, target := range []int{0, 1} {
		plan := copyJSON(*currentPlan(&view.Document))
		plan.Version++
		old := f.steps[target]
		old.Status = "pending"
		plan.Steps = append(plan.Steps, old)
		if target == 1 {
			plan.Steps[0].DependsOn = append(plan.Steps[0].DependsOn, old.ID)
		}
		if _, err := f.service.PutPlan(context.Background(), PutPlanRequest{Command: f.cmd("readmit-" + old.ID), Plan: plan}); !errors.Is(err, contract.ErrConflict) {
			t.Fatal("model reintroduced an unexecutable historical identity", target, err)
		}
	}
}

func TestConcurrentContinueAndStopFencePlanAdmission(t *testing.T) {
	t.Run("concurrent_keys", func(t *testing.T) {
		f, d := continuationFixture(t, false)
		continuationAsk(t, f, d)
		req := continuationAnswer(t, f, d)
		type result struct {
			r   contract.Receipt
			err error
		}
		results := make(chan result, 2)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for _, key := range []string{"continue-one", "continue-two"} {
			wg.Add(1)
			go func(key string) {
				defer wg.Done()
				<-start
				copy := req
				copy.Key = key
				r, err := f.service.ContinueStep(context.Background(), copy)
				results <- result{r, err}
			}(key)
		}
		close(start)
		wg.Wait()
		close(results)
		accepted := ""
		for got := range results {
			if got.err != nil && !errors.Is(got.err, contract.ErrConflict) {
				t.Fatal(got.err)
			}
			if got.err == nil {
				if accepted != "" && accepted != got.r.EntityID {
					t.Fatal("concurrent Continue branched")
				}
				accepted = got.r.EntityID
			}
		}
		view, _ := f.service.Get(context.Background(), f.id)
		if accepted == "" || len(view.Document.Continuations) != 1 || len(view.Document.Plans) != 2 || view.Document.Task.Usage.Replans != 1 {
			t.Fatal("non-atomic continuation admission")
		}
	})
	t.Run("stop_before_cas", func(t *testing.T) {
		f, d := continuationFixture(t, false)
		continuationAsk(t, f, d)
		req := continuationAnswer(t, f, d)
		f.store.saveHook = func(context.Context) error { return f.store.RequestStop(context.Background(), f.id) }
		if _, err := f.service.ContinueStep(context.Background(), req); !errors.Is(err, contract.ErrStopped) {
			t.Fatal("Stop lost the continuation CAS fence", err)
		}
		f.store.saveHook = nil
		view, _ := f.service.Get(context.Background(), f.id)
		if !view.StopRequested || len(view.Document.Continuations) != 0 || len(view.Document.Plans) != 1 {
			t.Fatal("Stop admitted a new continuation")
		}
	})
}

func TestContinueRejectsOversizedClarificationsWithoutTrimmingOrCommitting(t *testing.T) {
	f, d := continuationFixture(t, false)
	result := reportServiceReconResult(t)
	result.Outcome = "needs_input"
	for i := range 8 {
		result.Questions = append(result.Questions, strings.Repeat(string(rune('a'+i)), 1900))
	}
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("large-questions"), DelegationID: d, Status: "needs_input", Result: result}); err != nil {
		t.Fatal(err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	answerIDs := []string{}
	for _, q := range view.Document.Messages {
		if q.Kind != "question" {
			continue
		}
		r, err := f.service.AnswerQuestion(context.Background(), AnswerRequest{Command: f.cmd("large-answer-" + q.ID), QuestionID: q.ID, Text: strings.Repeat("z", 4000)})
		if err != nil {
			t.Fatal(err)
		}
		answerIDs = append(answerIDs, r.EntityID)
	}
	before, _ := f.service.Get(context.Background(), f.id)
	_, err := f.service.ContinueStep(context.Background(), ContinueStepRequest{Command: f.cmd("large-continue"), StepID: f.steps[0].ID, DelegationID: d, AnswerIDs: answerIDs})
	if !errors.Is(err, contract.ErrLimit) {
		t.Fatal("oversized sealed input reached new child admission", err)
	}
	after, _ := f.service.Get(context.Background(), f.id)
	if !reflect.DeepEqual(before.Document, after.Document) {
		t.Fatal("oversized context trimmed answers or committed a partial graph")
	}
}

func TestContinuationChainRetainsEveryExactClarificationAndOldResult(t *testing.T) {
	f, old := continuationFixture(t, false)
	continuationAsk(t, f, old)
	r, err := f.service.ContinueStep(context.Background(), continuationAnswer(t, f, old))
	if err != nil {
		t.Fatal(err)
	}
	d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("second-question-child"), PlanVersion: 2, StepID: r.EntityID})
	if err != nil {
		t.Fatal(err)
	}
	continuationAsk(t, f, d.EntityID)
	fresh := f
	view, _ := f.service.Get(context.Background(), f.id)
	fresh.steps = []contract.Step{view.Document.Steps[r.EntityID]}
	second, err := f.service.ContinueStep(context.Background(), continuationAnswer(t, fresh, d.EntityID))
	if err != nil {
		t.Fatal(err)
	}
	view, _ = f.service.Get(context.Background(), f.id)
	input, err := continuationInput(&view.Document, second.EntityID)
	if err != nil || input == nil || len(input.Clarifications) != 2 || input.PredecessorStepID != r.EntityID || input.Clarifications[0].OriginDelegationID != old || input.Clarifications[1].OriginDelegationID != d.EntityID {
		t.Fatal("continuation forgot an earlier immutable clarification", input, err)
	}
	if continuationCovered(&view.Document, f.steps[0].ID) {
		t.Fatal("another needs_input waived the original obligation")
	}
	bound := RoleBinding{Input: roles.Input{Continuation: input}}
	copy := cloneRoleBinding(bound)
	copy.Input.Continuation.Clarifications[0].Answer = "A port cannot mutate the sealed answer"
	if reflect.DeepEqual(copy.Input.Continuation, bound.Input.Continuation) || bound.Input.Continuation.Clarifications[0].Answer != "Inspect the first selected operation; keep the approved scope." {
		t.Fatal("role port shares mutable clarification storage")
	}
	last, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("last-ready-child"), PlanVersion: 3, StepID: second.EntityID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("last-ready"), DelegationID: last.EntityID, Status: "completed", Result: reportServiceReconResult(t)}); err != nil {
		t.Fatal(err)
	}
	view, _ = f.service.Get(context.Background(), f.id)
	if !continuationCovered(&view.Document, f.steps[0].ID) || !continuationCovered(&view.Document, r.EntityID) || view.Document.Delegations[old].Status != "needs_input" || view.Document.Delegations[d.EntityID].Status != "needs_input" {
		t.Fatal("final ready did not preserve and discharge the exact forward chain")
	}
}

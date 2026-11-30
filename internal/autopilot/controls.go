package autopilot

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/autopilot/contract"
)

// StopResult distinguishes durable acceptance from optional journal repair.
// Once Accepted is true, callers must not interpret journal failure as restart.
type StopResult struct {
	Accepted  bool
	Journaled bool
	Receipt   contract.Receipt
}

func (s *TaskService) Stop(ctx context.Context, cmd Command) (StopResult, error) {
	work, finish, err := s.begin(ctx)
	if err != nil {
		return StopResult{}, err
	}
	defer finish()
	if !validID(cmd.TaskID) || !validKey(cmd.Key) {
		return StopResult{}, public(contract.ErrInvalid)
	}
	if err := s.check(work); err != nil {
		return StopResult{}, err
	}
	if err := s.store.RequestStop(work, cmd.TaskID); err != nil {
		// The latch may have committed without an acknowledgement. Cancel local
		// I/O and fence new roots while preserving the unconfirmed API outcome.
		if !errors.Is(err, contract.ErrNotFound) && !errors.Is(err, contract.ErrInvalid) {
			s.markTrafficUncertain(cmd.TaskID)
		}
		return StopResult{}, public(err)
	}
	s.retireTask(cmd.TaskID)
	// The latch above remains independent of document/quota locks. Attempt
	// bookkeeping can be cancelled afterward; failure retains the owned links
	// and keeps the task visibly unresolved instead of releasing another slot.
	defer func() {
		cleanup, cancel := context.WithTimeout(work, 250*time.Millisecond)
		defer cancel()
		s.stopReproductionAttempts(cleanup, cmd.TaskID)
	}()
	journal, cancelJournal := context.WithTimeout(work, 250*time.Millisecond)
	defer cancelJournal()
	// Stop's latch is authoritative and does not compete on task revision. Repair
	// the normal state opportunistically; quota/CAS failure cannot undo acceptance.
	for attempt := 0; attempt < 3 && journal.Err() == nil; attempt++ {
		view, err := s.store.Get(journal, cmd.TaskID)
		if err != nil {
			break
		}
		cmd.ExpectedRevision = view.Document.Task.Revision
		r, err := s.mutate(journal, cmd, "task_stopped", struct{}{}, true, func(doc *contract.Document) (string, error) {
			if !doc.Task.State.Terminal() {
				doc.Task.State = contract.Stopping
			}
			return doc.Task.ID, nil
		})
		if err == nil {
			return StopResult{Accepted: true, Journaled: true, Receipt: r}, nil
		}
	}
	return StopResult{Accepted: true}, nil
}

type MessageRequest struct {
	Command
	Text string
}

func (s *TaskService) AddMessage(ctx context.Context, req MessageRequest) (contract.Receipt, error) {
	return s.mutate(ctx, req.Command, "message_received", req.Text, false, func(doc *contract.Document) (string, error) {
		if !bounded(req.Text, 4096) {
			return "", contract.ErrInvalid
		}
		if len(doc.Messages)+unansweredQuestions(doc)+1 > contract.MaxMessages {
			return "", contract.ErrLimit
		}
		id := uuid.NewString()
		doc.Messages = append(doc.Messages, contract.Message{ID: id, Kind: "user", Text: req.Text})
		return id, nil
	})
}

func (s *TaskService) AskQuestion(ctx context.Context, req MessageRequest) (contract.Receipt, error) {
	return s.mutate(ctx, req.Command, "question_asked", req.Text, false, func(doc *contract.Document) (string, error) {
		if !bounded(req.Text, 2048) || doc.Task.State != contract.Planning && doc.Task.State != contract.Ready && doc.Task.State != contract.Running && doc.Task.State != contract.WaitingUser {
			return "", contract.ErrInvalid
		}
		if unansweredQuestions(doc) >= 8 || len(doc.Messages)+unansweredQuestions(doc)+2 > contract.MaxMessages {
			return "", contract.ErrLimit
		}
		id := uuid.NewString()
		doc.Messages = append(doc.Messages, contract.Message{ID: id, Kind: "question", Text: req.Text})
		doc.Task.State = contract.WaitingUser
		return id, nil
	})
}

func unansweredQuestions(doc *contract.Document) int {
	answered := map[string]bool{}
	for _, m := range doc.Messages {
		if m.Kind == "answer" {
			answered[m.QuestionID] = true
		}
	}
	n := 0
	for _, m := range doc.Messages {
		if m.Kind == "question" && !answered[m.ID] {
			n++
		}
	}
	return n
}

type AnswerRequest struct {
	Command
	QuestionID, Text string
}

func (s *TaskService) AnswerQuestion(ctx context.Context, req AnswerRequest) (contract.Receipt, error) {
	return s.mutate(ctx, req.Command, "question_answered", struct{ Question, Text string }{req.QuestionID, req.Text}, true, func(doc *contract.Document) (string, error) {
		if doc.Task.State != contract.WaitingUser || !bounded(req.Text, 4096) || !validID(req.QuestionID) {
			return "", contract.ErrConflict
		}
		if len(doc.Messages) >= contract.MaxMessages {
			return "", contract.ErrLimit
		}
		found := false
		for _, message := range doc.Messages {
			if message.ID == req.QuestionID && message.Kind == "question" {
				found = true
			}
			if message.Kind == "answer" && message.QuestionID == req.QuestionID {
				return "", contract.ErrConflict
			}
		}
		if !found {
			return "", contract.ErrNotFound
		}
		id := uuid.NewString()
		doc.Messages = append(doc.Messages, contract.Message{ID: id, Kind: "answer", Text: req.Text, QuestionID: req.QuestionID})
		unanswered := false
		for _, question := range doc.Messages {
			if question.Kind != "question" {
				continue
			}
			answered := false
			for _, answer := range doc.Messages {
				if answer.Kind == "answer" && answer.QuestionID == question.ID {
					answered = true
					break
				}
			}
			if !answered {
				unanswered = true
				break
			}
		}
		if !unanswered {
			if !doc.Task.StartedAt.IsZero() && !pendingRequiredContinuation(doc) {
				doc.Task.State = contract.Running
			} else if !doc.Task.StartedAt.IsZero() {
				doc.Task.State = contract.WaitingUser
			} else if doc.Task.PlanVersion > 0 {
				doc.Task.State = contract.Ready
			} else {
				doc.Task.State = contract.Planning
			}
		}
		return id, nil
	})
}

type ApplyMessageRequest struct {
	Command
	MessageID string
}

func (s *TaskService) ApplyMessage(ctx context.Context, req ApplyMessageRequest) (contract.Receipt, error) {
	return s.mutate(ctx, req.Command, "message_applied", req.MessageID, false, func(doc *contract.Document) (string, error) {
		for i := range doc.Messages {
			if doc.Messages[i].ID == req.MessageID {
				if doc.Messages[i].Kind != "user" && doc.Messages[i].Kind != "answer" {
					return "", contract.ErrInvalid
				}
				doc.Messages[i].Applied = true
				return req.MessageID, nil
			}
		}
		return "", contract.ErrNotFound
	})
}

type FinalizeRequest struct {
	Command
	State     contract.State
	ReportRef string
}

func (s *TaskService) Finalize(ctx context.Context, req FinalizeRequest) (contract.Receipt, error) {
	r, err := s.mutate(ctx, req.Command, "task_finalized", struct {
		State  contract.State
		Report string
	}{req.State, req.ReportRef}, true, func(doc *contract.Document) (string, error) {
		if doc.Task.State.Terminal() || !req.State.Terminal() {
			return "", contract.ErrConflict
		}
		if s.fuzzerTaskUncertain(doc.Task.ID) || s.trafficTaskUncertain(doc.Task.ID) || s.attemptTrafficActive(doc.Task.ID) {
			return "", contract.ErrConflict
		}
		for _, step := range doc.FuzzerSteps {
			if step.ObservationPending {
				return "", contract.ErrConflict
			}
		}
		if pending, err := s.pendingReproductionAttempts(ctx, doc.Task.ID); err != nil {
			return "", err
		} else if pending {
			return "", contract.ErrConflict
		}
		if s.budgets != nil {
			budget, err := s.budgets.GetBudget(ctx, doc.Task.ID)
			if err != nil {
				return "", err
			}
			if budget.Outstanding != 0 {
				return "", contract.ErrConflict
			}
		}
		for _, d := range doc.Delegations {
			if d.Status == "running" {
				return "", contract.ErrConflict
			}
		}
		for _, turn := range doc.PlannerTurns {
			if turn.Status == "running" {
				return "", contract.ErrConflict
			}
		}
		for _, action := range doc.Actions {
			if !terminalAction(action.Status) {
				return "", contract.ErrConflict
			}
		}
		for _, resource := range doc.Resources {
			if !terminalResource(resource.Status) {
				return "", contract.ErrConflict
			}
		}
		if doc.Task.State == contract.Stopping && req.State != contract.Cancelled && req.State != contract.Interrupted {
			return "", contract.ErrStopped
		}
		if req.State == contract.Completed {
			if req.ReportRef == "" || doc.Task.StartedAt.IsZero() {
				return "", contract.ErrInvalid
			}
			for _, step := range doc.Steps {
				if step.Required && step.Status != "completed" && !obligationSuperseded(doc, step.ID) && !continuationCovered(doc, step.ID) {
					return "", contract.ErrConflict
				}
			}
		}
		if req.ReportRef != "" {
			report, err := s.GetTaskReport(ctx, doc.Task.ID, req.ReportRef)
			if err != nil {
				return "", err
			}
			if doc.ReportSeal == nil || doc.ReportSeal.ReportRef != req.ReportRef || report.FactsSHA256 != reportFactsSHA(*doc) {
				return "", contract.ErrConflict
			}
			if req.State == contract.Completed && !report.CompletionEligible {
				return "", contract.ErrConflict
			}
		}
		doc.Task.State, doc.Task.ReportRef = req.State, req.ReportRef
		return doc.Task.ID, nil
	})
	if err == nil {
		s.retireTask(req.TaskID)
	}
	return r, err
}

type EventPage struct {
	Events    []contract.Event
	Revision  int64
	Watermark int64
	Reset     bool
}

func (s *TaskService) Events(ctx context.Context, taskID string, after int64) (EventPage, error) {
	if after < 0 {
		return EventPage{}, public(contract.ErrInvalid)
	}
	v, err := s.Get(ctx, taskID)
	if err != nil {
		return EventPage{}, err
	}
	page := EventPage{Revision: v.Document.Task.Revision, Watermark: v.Document.LastSeq, Events: []contract.Event{}}
	if after > page.Watermark || len(v.Document.Events) > 0 && after < v.Document.Events[0].Seq-1 {
		page.Reset = true
		return page, nil
	}
	for _, event := range v.Document.Events {
		if event.Seq > after {
			page.Events = append(page.Events, event)
		}
	}
	return page, nil
}

func (s *TaskService) Compact(ctx context.Context, before time.Time, limit int) (int, error) {
	ctx, finish, err := s.begin(ctx)
	if err != nil {
		return 0, err
	}
	defer finish()
	if before.IsZero() || before.After(time.Now()) || limit < 1 || limit > 100 {
		return 0, public(contract.ErrInvalid)
	}
	if err := s.check(ctx); err != nil {
		return 0, err
	}
	n, err := s.store.Compact(ctx, before, limit)
	return n, public(err)
}

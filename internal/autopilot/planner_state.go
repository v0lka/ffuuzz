package autopilot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"ffuuzz/internal/autopilot/contract"
	plannersdk "ffuuzz/internal/autopilot/planner"
	"github.com/google/uuid"
)

type plannerTurnRequest struct {
	Command
	ClaimID            string
	PlanningOnly       bool
	workspaceExecution bool
	workspaceSequence  int64
}

func (s *TaskService) beginPlannerTurn(ctx context.Context, req plannerTurnRequest) (contract.Receipt, error) {
	return s.mutate(ctx, req.Command, "planner_started", struct{}{}, false, func(doc *contract.Document) (string, error) {
		// A later user command fences a queued older Workspace delivery at CAS.
		if req.workspaceSequence > 0 && doc.WorkspaceCheckpoint != nil && req.workspaceSequence != doc.WorkspaceCheckpoint.WakeupSeq {
			return "", contract.ErrConflict
		}
		if req.PlanningOnly && !doc.Task.StartedAt.IsZero() {
			return "", contract.ErrConflict
		}
		if !validID(req.ClaimID) || doc.Task.State != contract.Planning && doc.Task.State != contract.Ready && doc.Task.State != contract.Running {
			return "", contract.ErrConflict
		}
		if len(doc.PlannerTurns) >= contract.MaxPlannerTurns {
			return "", contract.ErrLimit
		}
		for _, turn := range doc.PlannerTurns {
			if turn.Status == "running" {
				return "", contract.ErrConflict
			}
		}
		if doc.PlannerTurns == nil {
			doc.PlannerTurns = make(map[string]contract.PlannerTurn)
		}
		id := uuid.NewString()
		turn := contract.PlannerTurn{ID: id, KeyHash: identity(req.TaskID, req.Key, "planner_started", struct{}{}).KeyHash, ClaimID: req.ClaimID, Epoch: s.epoch, Status: "running", Decisions: []contract.PlannerDecision{}, StartedAt: time.Now().UTC()}
		// Bind the host's phase decision to the exact accepted execution turn.
		if req.workspaceExecution {
			if req.PlanningOnly || doc.Task.StartedAt.IsZero() {
				return "", contract.ErrConflict
			}
			turn.WorkspaceProgress = workspaceProgress(*doc)
		}
		doc.PlannerTurns[id] = turn
		return id, nil
	})
}

type plannerDecisionRequest struct {
	Command
	TurnID, ClaimID string
	Index           int
	reportingStepID string
}

func (s *TaskService) openPlannerDecision(ctx context.Context, req plannerDecisionRequest) (contract.Receipt, error) {
	return s.mutate(ctx, req.Command, "planner_decision_opened", struct {
		Turn  string
		Index int
	}{req.TurnID, req.Index}, false, func(doc *contract.Document) (string, error) {
		turn, ok := doc.PlannerTurns[req.TurnID]
		if !ok || turn.Status != "running" || turn.ClaimID != req.ClaimID || turn.Epoch != s.epoch {
			return "", contract.ErrConflict
		}
		if doc.Task.State == contract.WaitingUser || unansweredQuestions(doc) > 0 {
			return "", contract.ErrConflict
		}
		if req.Index != len(turn.Decisions)+1 || req.Index > 12 {
			return "", contract.ErrInvalid
		}
		total := 0
		for _, t := range doc.PlannerTurns {
			total += len(t.Decisions)
		}
		if total >= contract.MaxPlannerDecisions {
			return "", contract.ErrLimit
		}
		messages := []string{}
		batch := []contract.Message{}
		view := &contract.View{Document: *doc}
		encodedBytes := 0
		for _, m := range doc.Messages {
			if !m.Applied && (m.Kind == "user" || m.Kind == "answer") && len(messages) < 16 {
				raw, _ := json.Marshal(m)
				if encodedBytes+len(raw) > 28<<10 {
					break
				}
				// Fit the complete boundary before fixing its exact ACK batch.
				// Selected refs and issued IDs consume the same 32 KiB envelope;
				// deferred guidance remains pending for a later decision.
				next := append(batch, m)
				if _, err := plannerBoundaryContext(view, doc.Task.GoalVersion, doc.Task.PlanVersion, next, plannerReportingBinding{stepID: req.reportingStepID}); err != nil {
					if len(batch) == 0 {
						return "", err
					}
					break
				}
				batch = next
				encodedBytes += len(raw)
				messages = append(messages, m.ID)
			}
		}
		decision := contract.PlannerDecision{ID: uuid.NewString(), Index: req.Index, MessageIDs: messages, GoalVersion: doc.Task.GoalVersion, PlanVersion: doc.Task.PlanVersion, SelectionHash: plannerSelectionHash(doc.Task)}
		turn.Decisions = append(turn.Decisions, decision)
		doc.PlannerTurns[turn.ID] = turn
		return decision.ID, nil
	})
}

type plannerAckRequest struct {
	Command
	TurnID, ClaimID, DecisionID string
}

func (s *TaskService) acknowledgePlannerMessages(ctx context.Context, req plannerAckRequest) (contract.Receipt, error) {
	return s.mutate(ctx, req.Command, "planner_messages_acknowledged", struct{ Turn, Decision string }{req.TurnID, req.DecisionID}, true, func(doc *contract.Document) (string, error) {
		turn, ok := doc.PlannerTurns[req.TurnID]
		if !ok || turn.Status != "running" || turn.ClaimID != req.ClaimID || turn.Epoch != s.epoch {
			return "", contract.ErrConflict
		}
		if doc.Task.State == contract.Stopping || doc.Task.State.Terminal() {
			return "", contract.ErrStopped
		}
		if doc.Task.State == contract.WaitingUser || unansweredQuestions(doc) > 0 {
			return "", plannersdk.ErrWaitingUser
		}
		for i, decision := range turn.Decisions {
			if decision.ID != req.DecisionID {
				continue
			}
			if decision.GoalVersion != doc.Task.GoalVersion || decision.PlanVersion != doc.Task.PlanVersion || decision.SelectionHash != plannerSelectionHash(doc.Task) {
				return "", contract.ErrConflict
			}
			ids := map[string]bool{}
			for _, id := range decision.MessageIDs {
				ids[id] = true
			}
			for i, m := range doc.Messages {
				if ids[m.ID] {
					if m.Kind != "user" && m.Kind != "answer" {
						return "", contract.ErrInvalid
					}
					doc.Messages[i].Applied = true
					delete(ids, m.ID)
				}
			}
			if len(ids) != 0 {
				return "", contract.ErrConflict
			}
			decision.Acknowledged = true
			turn.Decisions[i] = decision
			doc.PlannerTurns[turn.ID] = turn
			return decision.ID, nil
		}
		return "", contract.ErrNotFound
	})
}

func plannerSelectionHash(task contract.Task) string {
	raw, _ := json.Marshal(struct {
		Selected, Approved string
		Inputs             []string
		Limits             contract.Limits
		State              contract.State
		PlanningMode       contract.PlanningMode `json:"PlanningMode,omitempty"`
	}{task.ConstraintsRef, task.ApprovedConstraintsRef, task.InputRefs, task.Limits, task.State, task.PlanningMode})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

type plannerFinishRequest struct {
	Command
	TurnID, ClaimID, Status, Reply string
	Failure                        *contract.RoleFailure
	Prepared                       *plannerPreparedPlan
}

func (s *TaskService) completePlannerTurn(ctx context.Context, req plannerFinishRequest) (contract.Receipt, error) {
	return s.mutate(ctx, req.Command, "planner_completed", struct {
		Turn, Status, Reply string
		Failure             *contract.RoleFailure
	}{req.TurnID, req.Status, req.Reply, req.Failure}, true, func(doc *contract.Document) (string, error) {
		turn, ok := doc.PlannerTurns[req.TurnID]
		if !s.admittedControl(ctx) || !ok || turn.Status != "running" || turn.Epoch != s.epoch || turn.ClaimID != req.ClaimID {
			return "", contract.ErrConflict
		}
		if req.Status != "completed" && req.Status != "waiting_user" && req.Status != "failed" && req.Status != "interrupted" {
			return "", contract.ErrInvalid
		}
		if len(req.Reply) > 4096 || req.Reply != "" && !bounded(req.Reply, 4096) || req.Failure != nil && !validRoleFailure(req.Failure) {
			return "", contract.ErrInvalid
		}
		turn.Status, turn.Reply, turn.Failure = req.Status, req.Reply, req.Failure
		if req.Prepared != nil {
			err := s.validatePreparedPlan(ctx, doc, req.Prepared)
			if req.Prepared.turnID != req.TurnID || req.Prepared.claim != req.ClaimID || req.Status != "completed" {
				err = contract.ErrConflict
			}
			if err != nil {
				turn.Status, turn.Reply = "failed", ""
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					turn.Status = "interrupted"
				}
				turn.Failure = roleFailure(err, turn.Status)
			} else if req.Status == "completed" {
				turn.PreparedPlanVersion = req.Prepared.planVersion
			}
		}
		if doc.Task.State == contract.Stopping || doc.Task.State.Terminal() {
			turn.Status = "interrupted"
			turn.Reply = ""
			turn.Failure = &contract.RoleFailure{Code: "INTERRUPTED", Message: "Planner interaction was interrupted"}
		}
		turn.FinishedAt = time.Now().UTC()
		// The completed interaction and its selected next phase share one CAS.
		if turn.WorkspaceProgress != "" && doc.Task.State == contract.Running && unansweredQuestions(doc) == 0 {
			progress := workspaceProgress(*doc)
			if !workspaceUnappliedMessages(doc) && !workspaceOwnedWorkActive(doc) &&
				(turn.Status != "completed" || turn.WorkspaceProgress == progress || workspaceAnalysisFinished(doc)) {
				doc.ReportPendingFactsSHA256 = reportFactsSHA(*doc)
			} else if turn.Status == "completed" && turn.WorkspaceProgress != progress {
				// Retrying a command follows this exact chain, never the latest turn.
				turn.WorkspaceNext = workspacePlannerKey(doc.Task.ID, "next/"+turn.ID+"/"+progress)
			}
		}
		doc.PlannerTurns[turn.ID] = turn
		return turn.ID, nil
	})
}

// Retry only metadata CAS with unchanged command identity and facts.
func (s *TaskService) plannerCommand(ctx context.Context, taskID, key string, run func(Command) (contract.Receipt, error)) (contract.Receipt, error) {
	for i := 0; i < 8; i++ {
		v, err := s.Get(ctx, taskID)
		if err != nil {
			return contract.Receipt{}, err
		}
		r, err := run(Command{TaskID: taskID, Key: key, ExpectedRevision: v.Document.Task.Revision})
		if errors.Is(err, errPlannerNoProgress) || !errors.Is(err, contract.ErrConflict) {
			return r, err
		}
	}
	return contract.Receipt{}, public(contract.ErrConflict)
}

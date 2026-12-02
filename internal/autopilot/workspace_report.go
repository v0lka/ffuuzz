package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

// Quiescence is observed without calling a model. Stop does not cancel this
// observer, so actual owned cleanup can finish before a factual report seals.
func (w *Workspace) waitReportQuiescent(ctx context.Context, taskID string) error {
	cleanup, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		view, err := w.service.Get(cleanup, taskID)
		if err != nil {
			return err
		}
		if err := w.service.reportQuiescent(cleanup, &view.Document); err == nil {
			return nil
		} else if !errors.Is(err, contract.ErrConflict) {
			return err
		}
		select {
		case <-cleanup.Done():
			return cleanup.Err()
		case <-ticker.C:
		}
	}
}

func (w *Workspace) finishTaskReport(ctx context.Context, taskID string) error {
	w.executionPhase(ctx, taskID, contract.WorkspacePhaseReport)
	if err := w.waitReportQuiescent(ctx, taskID); err != nil {
		return err
	}
	view, err := w.service.Get(ctx, taskID)
	if err != nil || view.Document.Task.State.Terminal() {
		return err
	}
	if unansweredQuestions(&view.Document) > 0 && !view.StopRequested {
		return nil
	}
	if workspaceUnappliedMessages(&view.Document) && !view.StopRequested {
		return contract.ErrConflict
	}
	// Persist the chosen phase before capture can fail, including partial reports.
	if view.Document.ReportSeal == nil && !view.StopRequested && view.Document.Task.State == contract.Running {
		facts := reportFactsSHA(view.Document)
		if view.Document.ReportPendingFactsSHA256 != facts {
			key := "workspace-report-request/" + facts + "/" + strconv.FormatInt(view.Document.LastSeq, 10)
			_, err := w.service.plannerCommand(ctx, taskID, key, func(cmd Command) (contract.Receipt, error) {
				return w.service.mutate(ctx, cmd, "report_requested", facts, true, func(doc *contract.Document) (string, error) {
					if doc.Task.State != contract.Running || doc.Task.StartedAt.IsZero() || doc.ReportSeal != nil ||
						unansweredQuestions(doc) != 0 || workspaceUnappliedMessages(doc) || reportFactsSHA(*doc) != facts {
						return "", contract.ErrConflict
					}
					if err := w.service.reportQuiescent(ctx, doc); err != nil {
						return "", err
					}
					doc.ReportPendingFactsSHA256 = facts
					return doc.Task.ID, nil
				})
			})
			if err != nil {
				return err
			}
			view, err = w.service.Get(ctx, taskID)
			if err != nil {
				return err
			}
			if view.Document.ReportPendingFactsSHA256 != reportFactsSHA(view.Document) {
				return contract.ErrConflict
			}
		}
	}
	sourceID, reporterID := "", ""
	reporterRequired := true
	if view.Document.ReportSeal != nil {
		var saved contract.TaskReport
		if json.Unmarshal(view.Document.ReportSeal.Body, &saved) != nil {
			return contract.ErrInvalid
		}
		sourceID, reporterID = saved.SourceRef, saved.ReporterDelegationRef
		// Repair the exact accepted output policy, including legacy advisory
		// seals. Only newly sealed Workspace reports require ready advice.
		reporterRequired = saved.ReporterRequired
	} else {
		sourceID = uuid.NewSHA1(uuid.MustParse(taskID), []byte("workspace-report-source/"+reportFactsSHA(view.Document))).String()
		if _, err := w.service.CaptureTaskReportSource(ctx, taskID, sourceID, w.reports); err != nil {
			return err
		}
		// The source exists before the Reporter plan. Failure or lack of model,
		// plan or child budget still permits the deterministic factual fallback.
		if !view.StopRequested && view.Document.Task.State != contract.Stopping {
			reporterID, err = w.runReporter(ctx, taskID, sourceID)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			fresh, readErr := w.service.Get(ctx, taskID)
			if readErr != nil {
				return readErr
			}
			if unansweredQuestions(&fresh.Document) > 0 && !fresh.StopRequested {
				return nil
			}
			if workspaceUnappliedMessages(&fresh.Document) && !fresh.StopRequested {
				return contract.ErrConflict
			}
			// A failed Reporter is recorded in its turn/delegation. Publishing
			// cannot substitute another model result or repeat a child effect.
			_ = err
		}
	}
	if err := w.waitReportQuiescent(ctx, taskID); err != nil {
		return err
	}
	report, err := w.service.PublishTaskReport(ctx, PublishTaskReportRequest{TaskID: taskID, SourceRef: sourceID, ReporterDelegationRef: reporterID, ReporterRequired: reporterRequired})
	if err != nil {
		return err
	}
	saved, err := w.service.GetTaskReport(ctx, taskID, report.ID)
	if err != nil {
		return err
	}
	view, err = w.service.Get(ctx, taskID)
	if err != nil {
		return err
	}
	state := contract.Partial
	if view.StopRequested || view.Document.Task.State == contract.Stopping {
		state = contract.Cancelled
	} else if saved.CompletionEligible {
		state = contract.Completed
	}
	_, err = w.service.plannerCommand(ctx, taskID, "workspace-finalize/"+report.ID, func(cmd Command) (contract.Receipt, error) {
		return w.service.Finalize(ctx, FinalizeRequest{Command: cmd, State: state, ReportRef: report.ID})
	})
	return err
}

func (w *Workspace) runReporter(ctx context.Context, taskID, sourceID string) (string, error) {
	view, err := w.service.Get(ctx, taskID)
	if err != nil {
		return "", err
	}
	if !view.Document.Task.DeadlineAt.After(time.Now()) {
		return "", contract.ErrBudget
	}
	policy, err := w.service.loadPolicy(ctx, taskID, view.Document.Task.ApprovedConstraintsRef)
	if err != nil || !policy.AllowsTool("reporter", "get_task_report_input") {
		return "", contract.ErrPermission
	}
	reporterStep := workspaceReporterStep(sourceID)
	stepID := reporterStep.ID
	if _, exists := view.Document.Steps[stepID]; !exists {
		accepted := currentPlan(&view.Document)
		if accepted == nil {
			return "", contract.ErrConflict
		}
		steps := make([]contract.Step, 0, len(accepted.Steps)+1)
		for _, step := range accepted.Steps {
			step.Status = ""
			steps = append(steps, step)
		}
		sort.Slice(steps, func(i, j int) bool { return steps[i].ID < steps[j].ID })
		steps = append(steps, reporterStep)
		plan := contract.Plan{Version: view.Document.Task.PlanVersion + 1, ConstraintsRef: view.Document.Task.ApprovedConstraintsRef, Steps: steps, InputVersion: 1}
		_, err = w.service.plannerCommand(ctx, taskID, "workspace-reporter-plan/"+sourceID, func(cmd Command) (contract.Receipt, error) {
			return w.service.proposeReporterPlan(ctx, PutPlanRequest{Command: cmd, Plan: plan}, sourceID)
		})
		if err != nil {
			return "", err
		}
	}
	for interaction := 0; interaction < contract.MaxPlans; interaction++ {
		view, err = w.service.Get(ctx, taskID)
		if err != nil {
			return "", err
		}
		request := PlannerRequest{TaskID: taskID, Key: workspacePlannerKey(taskID, "reporter/"+sourceID), reportingStepID: stepID, reportingSourceID: sourceID, reportingPlanVersion: view.Document.Task.PlanVersion}
		observed, runErr := w.planner.Run(ctx, request)
		view, err = w.service.Get(ctx, taskID)
		if err != nil {
			return "", err
		}
		if delegation, ok := findDelegation(&view.Document, stepID); ok {
			return delegation.ID, runErr
		}
		// A real accepted Reporter-only replan can preserve the report facts
		// while changing the version fixed in the native delegation schema.
		// Refresh only that changed context, never an unchanged failed attempt.
		if runErr != nil || view.Document.Task.PlanVersion <= request.reportingPlanVersion ||
			observed.Failure != nil && observed.Failure.Code != "OPERATION_FAILED" && observed.Failure.Code != "INVALID_ROLE_RESULT" {
			return "", runErr
		}
		request.reportingPlanVersion = view.Document.Task.PlanVersion
		if _, err := w.planner.bindReporting(ctx, request, view); err != nil {
			return "", err
		}
		if err := w.waitReportQuiescent(ctx, taskID); err != nil {
			return "", err
		}
	}
	return "", contract.ErrLimit
}

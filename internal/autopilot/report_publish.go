package autopilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"sort"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
)

type PublishTaskReportRequest struct {
	TaskID, SourceRef, ReporterDelegationRef string
	ReporterRequired                         bool
}

// PublishTaskReport never calls a model. It consumes a committed child result,
// or produces a factual fallback, seals accounting and persists exact bytes.
// A failed snapshot write can be retried from the durable seal after restart.
func (s *TaskService) PublishTaskReport(ctx context.Context, req PublishTaskReportRequest) (*contract.Snapshot, error) {
	if !validID(req.TaskID) || !validID(req.SourceRef) || req.ReporterDelegationRef != "" && !validID(req.ReporterDelegationRef) {
		return nil, public(contract.ErrInvalid)
	}
	for retry := 0; retry < 5; retry++ {
		view, err := s.Get(ctx, req.TaskID)
		if err != nil {
			return nil, err
		}
		if view.Document.ReportSeal != nil {
			seal := view.Document.ReportSeal
			var saved contract.TaskReport
			if seal.SourceRef != req.SourceRef || json.Unmarshal(seal.Body, &saved) != nil || saved.ReporterDelegationRef != req.ReporterDelegationRef || saved.ReporterRequired != req.ReporterRequired {
				return nil, public(contract.ErrConflict)
			}
			return s.publishSealedReport(ctx, view.Document)
		}
		source, snapshot, err := s.GetReportSource(ctx, req.TaskID, req.SourceRef)
		if err != nil {
			return nil, err
		}
		_, err = s.mutate(ctx, Command{TaskID: req.TaskID, Key: "report-seal/" + req.SourceRef, ExpectedRevision: view.Document.Task.Revision}, "report_sealed", req, true, func(doc *contract.Document) (string, error) {
			if doc.ReportSeal != nil || doc.Task.State.Terminal() || source.FactsSHA256 != reportFactsSHA(*doc) {
				return "", contract.ErrConflict
			}
			if err := s.reportQuiescent(ctx, doc); err != nil {
				return "", err
			}
			report := contract.TaskReport{SchemaVersion: 1, Kind: "task_report", TaskID: req.TaskID, SourceRef: req.SourceRef, SourceSHA256: snapshot.SHA256, FactsSHA256: source.FactsSHA256, ReporterDelegationRef: req.ReporterDelegationRef, Fallback: true, Summary: fmt.Sprintf("Task facts: %d unique findings, %d finding/run associations, %d raw findings; %d recorded gaps.", source.UniqueFindings, source.FindingRunAssociations, source.RawFindings, len(source.Gaps)), PriorityFindingIDs: []string{}, Recommendations: json.RawMessage(`[]`), Limitations: append([]string{}, source.Gaps...), Accounting: doc.Task.Usage, AccountingRevision: doc.Task.Revision, CreatedAt: time.Now().UTC(), CompletionEligible: reportGoalEligible(*doc, source)}
			report.ManifestComplete = source.ManifestComplete
			report.ReporterRequired = req.ReporterRequired
			report.ReportingStatus = "not_requested"
			report.PendingSteps = []contract.ReportStep{}
			for _, step := range doc.Steps {
				if step.Status != "completed" && !obligationSuperseded(doc, step.ID) && !stepContinued(doc, step.ID) {
					report.PendingSteps = append(report.PendingSteps, contract.ReportStep{Ref: step.ID, Role: step.Role, Status: step.Status, Required: step.Required})
				}
			}
			sort.Slice(report.PendingSteps, func(i, j int) bool { return report.PendingSteps[i].Ref < report.PendingSteps[j].Ref })
			report.Questions = []string{}
			report.QuestionRefs = []string{}
			questionBytes := 0
			answered := map[string]bool{}
			for _, m := range doc.Messages {
				if m.Kind == "answer" {
					answered[m.QuestionID] = true
				}
			}
			for _, m := range doc.Messages {
				if m.Kind == "question" && !answered[m.ID] {
					report.QuestionRefs = append(report.QuestionRefs, m.ID)
					encoded, _ := json.Marshal(m.Text)
					if questionBytes+len(encoded) < 16<<10 {
						report.Questions = append(report.Questions, m.Text)
						questionBytes += len(encoded) + 1
					}
				}
			}
			report.QuestionCount = len(report.QuestionRefs)
			if report.QuestionCount > 0 {
				report.Limitations = append(report.Limitations, "unanswered_questions")
			}
			if len(report.Questions) < report.QuestionCount {
				report.Limitations = append(report.Limitations, "question_output_limit")
			}
			if !source.CountsExact {
				report.Summary = "Finding counts are lower bounds; full manifest is unavailable. " + report.Summary
			}
			if req.ReporterDelegationRef != "" {
				d, ok := doc.Delegations[req.ReporterDelegationRef]
				if !ok || d.Execution == nil || d.Execution.RoleID != "reporter" || doc.Steps[d.StepID].Role != "reporter" {
					return "", contract.ErrPermission
				}
				report.ReportingStatus = d.Status
				input, err := roles.ParseInput("reporter", d.Execution.Input)
				if err != nil || len(input.Input.Sources) != 1 || input.Input.Sources[0].ID != req.SourceRef {
					return "", contract.ErrPermission
				}
				if d.Result != nil && (d.Status == "completed" || d.Status == "partial" || d.Status == "needs_input") && roles.ValidateResult("reporter", d.Result) == nil {
					data, _ := roles.DecodeData("reporter", d.Result.Data)
					advice := data.(*roles.ReporterData)
					if reportAdviceGrounded(source, advice) {
						report.Fallback = false
						report.Summary = d.Result.Summary
						report.PriorityFindingIDs = append([]string{}, advice.PriorityFindingIDs...)
						report.Recommendations, _ = json.Marshal(advice.Recommendations)
						report.Limitations = append(report.Limitations, d.Result.Limitations...)
					}
				}
			}
			if report.Fallback {
				report.Limitations = append(report.Limitations, "reporter_advice_unavailable")
			}
			if req.ReporterRequired {
				d, exists := doc.Delegations[req.ReporterDelegationRef]
				if !exists || report.Fallback || d.Status != "completed" || d.Result == nil || d.Result.Outcome != "ready" {
					report.CompletionEligible = false
					report.Limitations = append(report.Limitations, "reporter_not_ready")
				}
			}
			if doc.Task.State == contract.Stopping {
				report.CompletionEligible = false
			}
			raw, err := json.Marshal(report)
			if err != nil || len(raw) > contract.MaxTaskReportBytes {
				return "", contract.ErrLimit
			}
			doc.ReportSeal = &contract.ReportSeal{SourceRef: req.SourceRef, ReportRef: uuid.NewSHA1(uuid.MustParse(req.SourceRef), []byte("task-report-v1")).String(), Body: raw}
			return doc.ReportSeal.ReportRef, nil
		})
		if err != nil && !errors.Is(err, contract.ErrConflict) {
			// Observe an exact committed seal after an unconfirmed acknowledgement.
			fresh, readErr := s.Get(ctx, req.TaskID)
			if readErr != nil || fresh.Document.ReportSeal == nil {
				return nil, err
			}
		}
	}
	view, err := s.Get(ctx, req.TaskID)
	if err != nil {
		return nil, err
	}
	if view.Document.ReportSeal == nil {
		return nil, public(contract.ErrConflict)
	}
	var saved contract.TaskReport
	if view.Document.ReportSeal.SourceRef != req.SourceRef || json.Unmarshal(view.Document.ReportSeal.Body, &saved) != nil || saved.ReporterDelegationRef != req.ReporterDelegationRef || saved.ReporterRequired != req.ReporterRequired {
		return nil, public(contract.ErrConflict)
	}
	return s.publishSealedReport(ctx, view.Document)
}

func reportAdviceGrounded(source *contract.ReportSource, data *roles.ReporterData) bool {
	findings := map[string]bool{}
	for _, f := range source.Findings {
		findings[f.FindingRef] = true
	}
	for _, id := range data.PriorityFindingIDs {
		if !findings[id] {
			return false
		}
	}
	for _, r := range data.Recommendations {
		if !findings[r.FindingID] {
			return false
		}
	}
	return true
}

func reportGoalEligible(doc contract.Document, source *contract.ReportSource) bool {
	if doc.Task.StartedAt.IsZero() || unansweredQuestions(&doc) > 0 || !source.ManifestComplete || !source.CountsExact {
		return false
	}
	for _, gap := range source.Gaps {
		if gap != "optional_steps_unfinished" && !reportGapCovered(&doc, source, gap) {
			return false
		}
	}
	required := 0
	for _, revision := range doc.GoalRevisions {
		covered := false
		for _, d := range doc.Delegations {
			step := doc.Steps[d.StepID]
			if step.Role != "reporter" && step.Required && !obligationSuperseded(&doc, step.ID) && d.PlanVersion > revision.PlanVersion && d.Status == "completed" {
				covered = true
			}
		}
		if !covered {
			return false
		}
	}
	for _, step := range doc.Steps {
		if !step.Required || obligationSuperseded(&doc, step.ID) {
			continue
		}
		if stepContinued(&doc, step.ID) {
			if !continuationCovered(&doc, step.ID) {
				return false
			}
			continue
		}
		if step.Role != "reporter" {
			required++
		}
		if step.Status != "completed" {
			return false
		}
		d, ok := findDelegation(&doc, step.ID)
		if !ok || d.Status != "completed" || d.Result == nil || d.Result.Outcome != "ready" || roles.ValidateResult(step.Role, d.Result) != nil {
			return false
		}
	}
	return required > 0
}

func reportGapCovered(doc *contract.Document, source *contract.ReportSource, code string) bool {
	// Legacy sources have no provenance for non-blocking historical gaps.
	if source.BlockingGaps == nil {
		return false
	}
	for _, blocking := range source.BlockingGaps {
		if blocking == code {
			return false
		}
	}
	switch code {
	case "unfinished_steps", "run_unavailable", "run_not_finished", "attempt_incomplete":
	default:
		return false
	}
	found := false
	for _, gap := range source.HistoricalGaps {
		if gap.Code == code {
			if !continuationCovered(doc, gap.StepRef) {
				return false
			}
			found = true
		}
	}
	return found
}

func (s *TaskService) publishSealedReport(ctx context.Context, doc contract.Document) (*contract.Snapshot, error) {
	seal := doc.ReportSeal
	if seal == nil {
		return nil, public(contract.ErrConflict)
	}
	if err := s.PutSnapshot(ctx, contract.Snapshot{ID: seal.ReportRef, TaskID: doc.Task.ID, Kind: "task_report", Content: append([]byte(nil), seal.Body...), ExpiresAt: doc.Task.CreatedAt.Add(365 * 24 * time.Hour)}); err != nil {
		return nil, err
	}
	return s.GetSnapshot(ctx, doc.Task.ID, seal.ReportRef)
}

func (s *TaskService) GetTaskReport(ctx context.Context, taskID, reportID string) (*contract.TaskReport, error) {
	snapshot, err := s.requireSnapshot(ctx, taskID, reportID, "task_report")
	if err != nil {
		return nil, public(err)
	}
	var report contract.TaskReport
	if len(snapshot.Content) > contract.MaxTaskReportBytes || json.Unmarshal(snapshot.Content, &report) != nil || report.SchemaVersion != 1 || report.Kind != "task_report" || report.TaskID != taskID {
		return nil, public(contract.ErrInvalid)
	}
	return &report, nil
}

// TaskReportManifest is complete across pages; priorities reorder, never filter.
func (s *TaskService) TaskReportManifest(ctx context.Context, taskID, reportID string, limit, offset int) ([]contract.ReportFinding, int, error) {
	if limit < 1 || limit > 50 || offset < 0 || offset > contract.MaxReportFindings {
		return nil, 0, public(contract.ErrInvalid)
	}
	report, err := s.GetTaskReport(ctx, taskID, reportID)
	if err != nil {
		return nil, 0, err
	}
	source, snapshot, err := s.GetReportSource(ctx, taskID, report.SourceRef)
	if err != nil {
		return nil, 0, err
	}
	if snapshot.SHA256 != report.SourceSHA256 {
		return nil, 0, public(contract.ErrConflict)
	}
	if !source.ManifestComplete {
		return nil, source.UniqueFindings, public(contract.ErrLimit)
	}
	ordered := make([]contract.ReportFinding, 0, len(source.Findings))
	byID := map[string]contract.ReportFinding{}
	for _, f := range source.Findings {
		byID[f.FindingRef] = f
	}
	for _, id := range report.PriorityFindingIDs {
		f, ok := byID[id]
		if !ok {
			return nil, 0, public(contract.ErrInvalid)
		}
		ordered = append(ordered, f)
		delete(byID, id)
	}
	for _, f := range source.Findings {
		if _, ok := byID[f.FindingRef]; ok {
			ordered = append(ordered, f)
		}
	}
	page := []contract.ReportFinding{}
	for i := offset; i < len(ordered) && i < offset+limit; i++ {
		f := ordered[i]
		f.Evidence = nil
		page = append(page, f)
	}
	return page, len(ordered), nil
}

// ExportTaskReport is optional and explicitly bounded independently of the
// mandatory saved summary and paged manifest. JSON encoding escapes HTML.
func (s *TaskService) ExportTaskReport(ctx context.Context, taskID, reportID string, maxBytes int) ([]byte, error) {
	if maxBytes < 1 || maxBytes > 8<<20 {
		return nil, public(contract.ErrInvalid)
	}
	report, err := s.GetTaskReport(ctx, taskID, reportID)
	if err != nil {
		return nil, err
	}
	source, snapshot, err := s.GetReportSource(ctx, taskID, report.SourceRef)
	if err != nil {
		return nil, err
	}
	if snapshot.SHA256 != report.SourceSHA256 {
		return nil, public(contract.ErrConflict)
	}
	if !source.ManifestComplete {
		return nil, public(contract.ErrLimit)
	}
	raw, err := json.Marshal(struct {
		Report *contract.TaskReport   `json:"report"`
		Source *contract.ReportSource `json:"source"`
	}{report, source})
	if err != nil || len(raw) > maxBytes {
		return nil, public(contract.ErrLimit)
	}
	return raw, nil
}

// RenderTaskReportSummary treats every model/user field as text. Full evidence
// and the complete manifest remain referenced, rather than hidden by priorities.
func (s *TaskService) RenderTaskReportSummary(ctx context.Context, taskID, reportID string) (string, error) {
	report, err := s.GetTaskReport(ctx, taskID, reportID)
	if err != nil {
		return "", err
	}
	source, snapshot, err := s.GetReportSource(ctx, taskID, report.SourceRef)
	if err != nil {
		return "", err
	}
	if snapshot.SHA256 != report.SourceSHA256 {
		return "", public(contract.ErrConflict)
	}
	tmpl := template.Must(template.New("task-report").Parse(`<article><h1>FFUUZZ task report</h1><p>{{.Source.Goal}}</p><p>{{.Report.Summary}}</p>{{if not .Source.CountsExact}}<p>Finding counts are lower bounds.</p>{{end}}<dl><dt>Unique findings</dt><dd>{{.Source.UniqueFindings}}</dd><dt>Finding/run associations</dt><dd>{{.Source.FindingRunAssociations}}</dd><dt>Raw findings</dt><dd>{{.Source.RawFindings}}</dd><dt>Target attempts</dt><dd>{{.Report.Accounting.TargetAttempts}}</dd><dt>Model calls</dt><dd>{{.Report.Accounting.ModelCalls}}</dd></dl><ul>{{range .Report.Limitations}}<li>{{.}}</li>{{end}}</ul>{{if .Source.ManifestComplete}}<p>Complete manifest: {{.Report.SourceRef}}</p>{{else}}<p>Full manifest unavailable. Source: {{.Report.SourceRef}}</p>{{end}}</article>`))
	var output bytes.Buffer
	if err := tmpl.Execute(&output, struct {
		Source *contract.ReportSource
		Report *contract.TaskReport
	}{source, report}); err != nil {
		return "", public(contract.ErrInvalid)
	}
	return output.String(), nil
}

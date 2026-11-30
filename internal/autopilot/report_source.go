package autopilot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"time"

	"ffuuzz/internal/autopilot/contract"
)

type ReportCapturePorts struct {
	Run      func(context.Context, string, string) (contract.ReportRun, error)
	Findings func(context.Context, string, string, int, int) ([]string, error)
	Finding  func(context.Context, string, string, string, []string) (contract.ReportFinding, error)
}

// reportFactsSHA excludes reporting itself and inference accounting, which have
// a later cutoff. It includes all historical obligations and private execution
// identities by digest only; those private inputs never enter a report.
func reportFactsSHA(doc contract.Document) string {
	messages := []contract.Message{}
	for _, message := range doc.Messages {
		// Reporter may ask questions after the source cutoff. User answers and
		// new user guidance still change provenance; open questions gate completion.
		if message.Kind == "question" {
			continue
		}
		message.Applied = false
		messages = append(messages, message)
	}
	steps := map[string]contract.Step{}
	delegations := map[string]contract.Delegation{}
	for id, step := range doc.Steps {
		if step.Role != "reporter" {
			steps[id] = step
		}
	}
	for id, d := range doc.Delegations {
		if _, ok := steps[d.StepID]; ok {
			delegations[id] = d
		}
	}
	raw, _ := json.Marshal(struct {
		Goal              string
		GoalVersion       int64
		GoalHistory       []contract.GoalRevision
		Inputs            []string
		Approved          string
		ConstraintHistory []string
		Limits            contract.Limits
		Steps             map[string]contract.Step
		Delegations       map[string]contract.Delegation
		Runs              map[string]contract.FuzzerStep
		Actions           map[string]contract.Action
		Resources         map[string]contract.Resource
		Messages          []contract.Message
		Continuations     map[string]contract.StepContinuation `json:"Continuations,omitempty"`
		PlanningMode      contract.PlanningMode                `json:"PlanningMode,omitempty"`
	}{doc.Task.Goal, doc.Task.GoalVersion, doc.GoalRevisions, doc.Task.InputRefs, doc.Task.ApprovedConstraintsRef, doc.ConstraintHistory, doc.Task.Limits, steps, delegations, doc.FuzzerSteps, doc.Actions, doc.Resources, messages, doc.Continuations, doc.Task.PlanningMode})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func reportGap(source *contract.ReportSource, code string) {
	source.Gaps = appendReportGap(source.Gaps, code)
	if code == "optional_steps_unfinished" {
		return
	}
	source.BlockingGaps = appendReportGap(source.BlockingGaps, code)
}

func appendReportGap(gaps []string, code string) []string {
	for _, gap := range gaps {
		if gap == code {
			return gaps
		}
	}
	return append(gaps, code)
}

func reportHistoricalGap(source *contract.ReportSource, doc *contract.Document, stepID, code string) {
	if !continuationCovered(doc, stepID) {
		reportGap(source, code)
		return
	}
	source.Gaps = appendReportGap(source.Gaps, code)
	for _, gap := range source.HistoricalGaps {
		if gap.Code == code && gap.StepRef == stepID {
			return
		}
	}
	source.HistoricalGaps = append(source.HistoricalGaps, contract.ReportHistoricalGap{Code: code, StepRef: stepID})
}

// CaptureTaskReportSource freezes facts once under a caller-retained UUID.
// A retry observes those same bytes, including after live data disappears.
func (s *TaskService) CaptureTaskReportSource(ctx context.Context, taskID, sourceID string, ports ReportCapturePorts) (*contract.Snapshot, error) {
	ctx, finish, err := s.beginObservation(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	if !validID(taskID) || !validID(sourceID) || ports.Run == nil || ports.Findings == nil || ports.Finding == nil {
		return nil, public(contract.ErrInvalid)
	}
	if _, snapshot, err := s.GetReportSource(ctx, taskID, sourceID); !errors.Is(err, contract.ErrNotFound) {
		return snapshot, err
	}
	view, err := s.Get(ctx, taskID)
	if err != nil {
		return nil, err
	}
	doc := view.Document
	if doc.ReportSeal != nil || doc.Task.State.Terminal() {
		return nil, public(contract.ErrConflict)
	}
	if err := s.reportQuiescent(ctx, &doc); err != nil {
		return nil, public(err)
	}
	source := contract.ReportSource{SchemaVersion: 1, Kind: "task_report_source", TaskID: taskID, SourceRef: sourceID, Revision: doc.Task.Revision, FactsSHA256: reportFactsSHA(doc), Goal: doc.Task.Goal, GoalVersion: doc.Task.GoalVersion, GoalHistory: append([]contract.GoalRevision{}, doc.GoalRevisions...), PlanVersion: doc.Task.PlanVersion, State: doc.Task.State, ApprovedConstraintsRef: doc.Task.ApprovedConstraintsRef, Limits: doc.Task.Limits, Usage: doc.Task.Usage, Inputs: []contract.ReportIdentity{}, Constraints: []contract.ReportIdentity{}, Steps: []contract.ReportStep{}, Runs: []contract.ReportRun{}, Findings: []contract.ReportFinding{}, Attempts: []contract.ReportAttempt{}, Gaps: []string{}, PlanningMode: doc.Task.PlanningMode}
	source.ManifestComplete, source.CountsExact = true, true
	source.BlockingGaps = []string{}
	for _, continuation := range doc.Continuations {
		source.Continuations = append(source.Continuations, continuation)
	}
	sort.Slice(source.Continuations, func(i, j int) bool { return source.Continuations[i].ID < source.Continuations[j].ID })
	source.ConstraintHistory = append([]string{}, doc.ConstraintHistory...)
	for _, id := range doc.Task.InputRefs {
		identity := contract.ReportIdentity{Ref: id, Kind: "input"}
		snapshot, err := s.GetSnapshot(ctx, taskID, id)
		if err != nil && !errors.Is(err, contract.ErrNotFound) {
			return nil, err
		}
		if snapshot != nil {
			identity.SHA256, identity.Available = snapshot.SHA256, snapshot.Available
		}
		if !identity.Available {
			reportGap(&source, "input_unavailable")
		}
		source.Inputs = append(source.Inputs, identity)
	}
	refs := map[string]bool{doc.Task.ApprovedConstraintsRef: true}
	for _, ref := range doc.ConstraintHistory {
		refs[ref] = true
	}
	for _, plan := range doc.Plans {
		refs[plan.ConstraintsRef] = true
	}
	constraintRefs := []string{}
	for id := range refs {
		if id != "" {
			constraintRefs = append(constraintRefs, id)
		}
	}
	sort.Strings(constraintRefs)
	for _, id := range constraintRefs {
		snapshot, err := s.GetSnapshot(ctx, taskID, id)
		if errors.Is(err, contract.ErrNotFound) {
			source.Constraints = append(source.Constraints, contract.ReportIdentity{Ref: id, Kind: "constraints"})
			reportGap(&source, "constraints_unavailable")
			continue
		} else if err != nil {
			return nil, err
		}
		identity := contract.ReportIdentity{Ref: id, Kind: "constraints", SHA256: snapshot.SHA256, Available: snapshot.Available}
		if snapshot.Available {
			identity.Policy = append(json.RawMessage(nil), snapshot.Content...)
		} else {
			reportGap(&source, "constraints_unavailable")
		}
		source.Constraints = append(source.Constraints, identity)
	}
	for _, step := range doc.Steps {
		if step.Role == "reporter" {
			continue
		}
		r := contract.ReportStep{Ref: step.ID, Role: step.Role, Status: step.Status, Required: step.Required, Superseded: obligationSuperseded(&doc, step.ID)}
		r.ContinuedByStepID, _ = continuationSuccessor(&doc, step.ID)
		if d, ok := findDelegation(&doc, step.ID); ok && d.Result != nil {
			r.Result = cloneRoleResult(d.Result)
		}
		if step.Status != "completed" && !r.Superseded {
			if step.Required {
				reportHistoricalGap(&source, &doc, step.ID, "unfinished_steps")
			} else {
				reportGap(&source, "optional_steps_unfinished")
			}
		}
		source.Steps = append(source.Steps, r)
	}
	sort.Slice(source.Steps, func(i, j int) bool { return source.Steps[i].Ref < source.Steps[j].Ref })
	memberships := map[string][]string{}
	campaigns := map[string]string{}
	seenRuns := map[string]bool{}
	for _, state := range doc.FuzzerSteps {
		if state.RunID == "" {
			reportHistoricalGap(&source, &doc, state.StepID, "run_unavailable")
			continue
		}
		if seenRuns[state.RunID] || !reportOwnsRun(doc, state) {
			return nil, public(contract.ErrPermission)
		}
		seenRuns[state.RunID] = true
		run, err := ports.Run(ctx, state.CampaignID, state.RunID)
		if errors.Is(err, contract.ErrNotFound) {
			run = contract.ReportRun{CampaignRef: state.CampaignID, RunRef: state.RunID, Status: "unknown"}
			source.ManifestComplete, source.CountsExact = false, false
			reportGap(&source, "run_unavailable")
		} else if err != nil {
			return nil, public(err)
		}
		if run.RunRef != state.RunID || run.CampaignRef != state.CampaignID || run.TestsTotal < 0 || run.RawFindings < 0 {
			return nil, public(contract.ErrInvalid)
		}
		source.Runs = append(source.Runs, run)
		source.RawFindings += run.RawFindings
		if !run.StatisticsAvailable {
			reportGap(&source, "statistics_unavailable")
		}
		if run.Status != "FINISHED" {
			if run.Status == "STOPPED" || run.Status == "FAILED" {
				reportHistoricalGap(&source, &doc, state.StepID, "run_not_finished")
			} else {
				reportGap(&source, "run_not_finished")
			}
		}
		if !source.ManifestComplete {
			continue
		}
		for offset := 0; ; offset += 50 {
			ids, err := ports.Findings(ctx, state.CampaignID, state.RunID, 50, offset)
			if err != nil {
				return nil, public(err)
			}
			if len(ids) > 50 {
				return nil, public(contract.ErrInvalid)
			}
			for _, id := range ids {
				if !validID(id) || campaigns[id] != "" && campaigns[id] != state.CampaignID {
					return nil, public(contract.ErrPermission)
				}
				for _, run := range memberships[id] {
					if run == state.RunID {
						return nil, public(contract.ErrConflict)
					}
				}
				campaigns[id] = state.CampaignID
				memberships[id] = append(memberships[id], state.RunID)
				source.FindingRunAssociations++
			}
			if len(memberships) > contract.MaxReportFindings {
				source.ManifestComplete, source.CountsExact = false, false
				reportGap(&source, "finding_manifest_limit")
				break
			}
			if len(ids) < 50 {
				break
			}
		}
	}
	sort.Slice(source.Runs, func(i, j int) bool { return source.Runs[i].RunRef < source.Runs[j].RunRef })
	ids := []string{}
	for id := range memberships {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	source.UniqueFindings = len(ids)
	if !source.ManifestComplete {
		ids = []string{}
	}
	evidenceBytes := 0
	for _, id := range ids {
		sort.Strings(memberships[id])
		finding, err := ports.Finding(ctx, sourceID, campaigns[id], id, memberships[id])
		if err != nil {
			return nil, public(err)
		}
		if finding.FindingRef != id || !reflect.DeepEqual(finding.RunRefs, memberships[id]) || !validID(finding.EvidenceRef) || !objectJSON(finding.Evidence, 24<<10) {
			return nil, public(contract.ErrInvalid)
		}
		if evidenceBytes+len(finding.Evidence) > contract.MaxReportEvidenceBytes {
			finding.Evidence = json.RawMessage(`{"state":"unavailable","reason":"report_evidence_limit"}`)
			finding.EvidenceState = "unavailable"
			reportGap(&source, "evidence_output_limit")
		} else {
			evidenceBytes += len(finding.Evidence)
		}
		if finding.EvidenceState != "ready" {
			reportGap(&source, "evidence_incomplete")
		}
		source.Findings = append(source.Findings, finding)
	}
	if s.attempts != nil {
		records, err := s.ListReproductionAttempts(ctx, taskID, contract.MaxTaskAttempts, 0)
		if err != nil {
			return nil, err
		}
		for _, r := range records {
			if !contract.ValidAttemptResult(r.State, r.Runs, r.Result) {
				return nil, public(contract.ErrInvalid)
			}
			source.Attempts = append(source.Attempts, contract.ReportAttempt{Ref: r.ID, StepRef: r.Owner.StepID, DelegationRef: r.Owner.DelegationID, FindingRef: r.Source.FindingID, RunRef: r.Source.OccurrenceRunID, EvidenceRef: r.Source.EvidenceID, SourceSnapshot: contract.ReportIdentity{Ref: r.Source.SnapshotID, Kind: "triage_evidence", SHA256: r.Source.SnapshotSHA256}, State: r.State, Result: copyExecutedAttemptResult(r.Result)})
			snapshot, err := s.GetSnapshot(ctx, taskID, r.Source.SnapshotID)
			if err != nil && !errors.Is(err, contract.ErrNotFound) {
				return nil, err
			}
			if snapshot != nil && snapshot.SHA256 != r.Source.SnapshotSHA256 {
				return nil, public(contract.ErrConflict)
			}
			available := snapshot != nil && snapshot.Available
			source.Attempts[len(source.Attempts)-1].SourceSnapshot.Available = available
			if !available {
				reportGap(&source, "attempt_source_unavailable")
			}
			if r.State != contract.AttemptCompleted || r.Result.Verdict == "inconclusive" {
				if r.State.Terminal() {
					reportHistoricalGap(&source, &doc, r.Owner.StepID, "attempt_incomplete")
				} else {
					reportGap(&source, "attempt_incomplete")
				}
			}
		}
	}
	sort.Slice(source.Attempts, func(i, j int) bool { return source.Attempts[i].Ref < source.Attempts[j].Ref })
	sort.Strings(source.Gaps)
	sort.Strings(source.BlockingGaps)
	sort.Slice(source.HistoricalGaps, func(i, j int) bool {
		if source.HistoricalGaps[i].Code == source.HistoricalGaps[j].Code {
			return source.HistoricalGaps[i].StepRef < source.HistoricalGaps[j].StepRef
		}
		return source.HistoricalGaps[i].Code < source.HistoricalGaps[j].Code
	})
	fresh, err := s.Get(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if source.FactsSHA256 != reportFactsSHA(fresh.Document) {
		return nil, public(contract.ErrConflict)
	}
	raw, err := json.Marshal(source)
	if err != nil {
		return nil, public(contract.ErrInvalid)
	}
	if len(raw) > contract.MaxSnapshotBytes {
		for i := range source.Constraints {
			source.Constraints[i].Policy = nil
		}
		reportGap(&source, "policy_output_limit")
		raw, err = json.Marshal(source)
	}
	if err == nil && len(raw) > contract.MaxSnapshotBytes {
		for i := range source.Steps {
			source.Steps[i].Result = nil
		}
		reportGap(&source, "analysis_output_limit")
		raw, err = json.Marshal(source)
	}
	if err == nil && len(raw) > contract.MaxSnapshotBytes {
		// Preserve the mandatory bounded factual summary. An unavailable full
		// manifest is explicit and can never support completed or a full export.
		source.Findings = []contract.ReportFinding{}
		source.ManifestComplete = false
		reportGap(&source, "manifest_output_limit")
		sort.Strings(source.Gaps)
		raw, err = json.Marshal(source)
		if err != nil || len(raw) > contract.MaxSnapshotBytes {
			return nil, public(contract.ErrLimit)
		}
	}
	if err != nil {
		return nil, public(contract.ErrInvalid)
	}
	if err := s.PutSnapshot(ctx, contract.Snapshot{ID: sourceID, TaskID: taskID, Kind: "report", Content: raw, ExpiresAt: doc.Task.CreatedAt.Add(365 * 24 * time.Hour)}); err != nil {
		return nil, err
	}
	_, snapshot, err := s.GetReportSource(ctx, taskID, sourceID)
	return snapshot, err
}

func reportOwnsRun(doc contract.Document, state contract.FuzzerStep) bool {
	for _, r := range doc.Resources {
		if r.Kind == "run" && r.ResourceID == state.CampaignID && r.RunID == state.RunID {
			a := doc.Actions[r.ActionID]
			if a.StepID == state.StepID && a.Kind == "campaign_start" {
				return true
			}
		}
	}
	return false
}

func (s *TaskService) GetReportSource(ctx context.Context, taskID, sourceID string) (*contract.ReportSource, *contract.Snapshot, error) {
	snapshot, err := s.requireSnapshot(ctx, taskID, sourceID, "report")
	if err != nil {
		return nil, nil, err
	}
	var source contract.ReportSource
	if json.Unmarshal(snapshot.Content, &source) != nil || source.SchemaVersion != 1 || source.Kind != "task_report_source" || source.TaskID != taskID || source.SourceRef != sourceID || !digestString(source.FactsSHA256) || !source.PlanningMode.Valid() || len(source.Findings) > contract.MaxReportFindings || source.UniqueFindings < len(source.Findings) || source.ManifestComplete && source.UniqueFindings != len(source.Findings) || len(source.Steps) > contract.MaxSteps || len(source.Attempts) > contract.MaxTaskAttempts {
		return nil, nil, public(contract.ErrInvalid)
	}
	seen := map[string]bool{}
	for _, finding := range source.Findings {
		if !validID(finding.FindingRef) || seen[finding.FindingRef] || !validID(finding.EvidenceRef) || !objectJSON(finding.Evidence, 24<<10) {
			return nil, nil, public(contract.ErrInvalid)
		}
		seen[finding.FindingRef] = true
	}
	if !reportGapProvenanceValid(&source) {
		return nil, nil, public(contract.ErrInvalid)
	}
	return &source, snapshot, nil
}

func reportGapProvenanceValid(source *contract.ReportSource) bool {
	if source.BlockingGaps == nil {
		return len(source.HistoricalGaps) == 0
	}
	all, accounted := map[string]bool{}, map[string]bool{}
	for _, code := range source.Gaps {
		all[code] = true
		if code == "optional_steps_unfinished" {
			accounted[code] = true
		}
	}
	for _, code := range source.BlockingGaps {
		if !all[code] {
			return false
		}
		accounted[code] = true
	}
	steps := map[string]contract.ReportStep{}
	for _, step := range source.Steps {
		steps[step.Ref] = step
	}
	for _, gap := range source.HistoricalGaps {
		step, exists := steps[gap.StepRef]
		if !all[gap.Code] || !exists || !validID(step.ContinuedByStepID) {
			return false
		}
		switch gap.Code {
		case "unfinished_steps", "run_unavailable", "run_not_finished", "attempt_incomplete":
		default:
			return false
		}
		accounted[gap.Code] = true
	}
	for code := range all {
		if !accounted[code] {
			return false
		}
	}
	return true
}

func (s *TaskService) ValidateReportSource(ctx context.Context, taskID, sourceID string) error {
	source, _, err := s.GetReportSource(ctx, taskID, sourceID)
	if err != nil {
		return err
	}
	view, err := s.Get(ctx, taskID)
	if err != nil {
		return err
	}
	if source.FactsSHA256 != reportFactsSHA(view.Document) {
		return public(contract.ErrConflict)
	}
	return nil
}

func (s *TaskService) reportQuiescent(ctx context.Context, doc *contract.Document) error {
	// A persisted terminal turn/delegation can become observable before its
	// collector actually returns. Preparation also owns a cancellable worker
	// before a delegation exists. Stop must wait for those real owners rather
	// than treating an interrupted observing turn as proof of their exit.
	s.mu.Lock()
	collectorActive := s.plannerRuns[doc.Task.ID] != nil
	for key := range s.roleRuns {
		if strings.HasPrefix(key, doc.Task.ID+"/") {
			collectorActive = true
			break
		}
	}
	s.mu.Unlock()
	if collectorActive {
		return contract.ErrConflict
	}
	if s.fuzzerTaskUncertain(doc.Task.ID) || s.trafficTaskUncertain(doc.Task.ID) || s.attemptTrafficActive(doc.Task.ID) {
		return contract.ErrConflict
	}
	for _, state := range doc.FuzzerSteps {
		if state.ObservationPending {
			return contract.ErrConflict
		}
	}
	for _, d := range doc.Delegations {
		// Legacy metadata-only delegations have no dispatcher to acknowledge
		// cleanup. Their terminal links are authoritative after trusted settlement.
		if d.Status == "running" || d.CleanupPending && (d.Execution != nil || stepHasWork(doc, d.StepID)) {
			return contract.ErrConflict
		}
	}
	for _, turn := range doc.PlannerTurns {
		if turn.Status == "running" {
			return contract.ErrConflict
		}
	}
	for _, a := range doc.Actions {
		if !terminalAction(a.Status) {
			return contract.ErrConflict
		}
	}
	for _, r := range doc.Resources {
		if !terminalResource(r.Status) {
			return contract.ErrConflict
		}
	}
	if s.budgets != nil {
		b, err := s.budgets.GetBudget(ctx, doc.Task.ID)
		if err != nil {
			return err
		}
		if b.Outstanding != 0 {
			return contract.ErrConflict
		}
	}
	pending, err := s.pendingReproductionAttempts(ctx, doc.Task.ID)
	if err != nil {
		return err
	}
	if pending {
		return contract.ErrConflict
	}
	return nil
}

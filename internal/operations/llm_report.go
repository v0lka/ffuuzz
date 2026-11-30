package operations

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"ffuuzz/internal/completion"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/contract"
	"ffuuzz/internal/operations/jobruntime"
	"ffuuzz/internal/triage"
)

// Reports use the configured provider but own their independent durable lifecycle.
type ReportGenerator interface {
	GenerateReport(context.Context, []triage.LLMReportInput) (string, error)
}

// Concrete generators can reject impossible output before a durable receipt exists.
type reportInputValidator interface {
	ValidateReportInput([]triage.LLMReportInput) error
}

// Selected snapshots bound database reads even for campaigns larger than exports.
type llmReportSnapshotStore interface {
	LLMReportSnapshot(context.Context, string, []string) (*model.CampaignReportSnapshot, error)
}

type LLMReportStore interface {
	LookupLLMReport(context.Context, string) (*model.LLMReport, error)
	CreateLLMReport(context.Context, model.LLMReport) (*model.LLMReport, bool, error)
	GetLLMReport(context.Context, string) (*model.LLMReport, error)
	ListLLMReports(context.Context, string, int, int) ([]model.LLMReport, error)
	ClaimLLMReport(context.Context, string) (bool, error)
	FinishLLMReport(context.Context, model.LLMReport) error
	CancelLLMReport(context.Context, string) (*model.LLMReport, error)
}

func (s *AnalysisService) ReportGenerationEnabled() bool {
	return s.cfg.LLMReports != nil && (s.backends.hasReportGenerator() || s.backends.hasResolver() && s.backends.LLMEnabled())
}

// Repeated keys address the accepted snapshot, even if sources or settings change.
func (s *AnalysisService) StartLLMReport(ctx context.Context, campaign, key string, in model.LLMReportInput) (*model.LLMReport, error) {
	id, err := uuid.Parse(campaign)
	if err != nil {
		return nil, Fail("INVALID_ID", "a valid UUID is required", KindInvalid)
	}
	campaign = id.String()
	if !batchRequestKey.MatchString(key) {
		return nil, Fail("INVALID_IDEMPOTENCY_KEY", "Idempotency-Key must contain 8–128 ASCII letters, digits, dots, underscores, colons or hyphens", KindInvalid)
	}
	if len(in.FindingIDs) > 100 {
		return nil, Fail("REPORT_SELECTION_TOO_LARGE", "select at most 100 findings", KindUnprocessable)
	}
	in.FindingIDs = append([]string{}, in.FindingIDs...)
	for i, raw := range in.FindingIDs {
		v, err := uuid.Parse(raw)
		if err != nil {
			return nil, Fail("INVALID_ID", "a valid UUID is required", KindInvalid)
		}
		in.FindingIDs[i] = v.String()
	}
	sort.Strings(in.FindingIDs)
	for i := 1; i < len(in.FindingIDs); i++ {
		if in.FindingIDs[i] == in.FindingIDs[i-1] {
			return nil, Fail("INVALID_SELECTION", "finding IDs must be distinct", KindUnprocessable)
		}
	}
	if s.cfg.LLMReports == nil {
		return nil, Fail("UNAVAILABLE", "LLM report storage is unavailable", KindUnavailable)
	}
	keyHash := reportHash([]byte(campaign + "\n" + key))
	args, _ := json.Marshal(in)
	fingerprint := reportHash(args)
	receiptKey := "report:" + keyHash
	if value, found, err := s.pendingLLM(ctx, receiptKey, fingerprint); found {
		if err != nil {
			return nil, err
		}
		return value.(*model.LLMReport), nil
	}
	previous, err := s.cfg.LLMReports.LookupLLMReport(ctx, keyHash)
	if err != nil {
		return nil, err
	}
	if previous != nil {
		if previous.Fingerprint != fingerprint {
			return nil, Fail("IDEMPOTENCY_CONFLICT", "request key was already used with different arguments", KindConflict)
		}
		return previous, nil
	}
	admission, finish, err := s.coordinator.Tasks.Begin(ctx, "llm_acceptance_request", 16, 20*time.Second)
	if err != nil {
		return nil, jobruntime.TaskError(err, Fail("UNAVAILABLE", "report service is shutting down", KindUnavailable), Fail("BUSY", "LLM acceptance capacity reached", KindBusy))
	}
	defer finish()
	ctx = admission
	_, generator, err := s.campaignLLMBackend(ctx, campaign)
	if err != nil {
		return nil, err
	}
	if generator == nil {
		return nil, Fail("LLM_DISABLED", "LLM report generation is not configured", KindUnavailable)
	}
	if s.cfg.Reports == nil {
		return nil, Fail("REPORT_UNAVAILABLE", "campaign report storage unavailable", KindUnavailable)
	}
	// One repeatable-read snapshot binds all selected metadata before acceptance.
	var source *model.CampaignReportSnapshot
	if store, ok := s.cfg.Reports.(llmReportSnapshotStore); ok {
		source, err = store.LLMReportSnapshot(admission, campaign, in.FindingIDs)
		if err == model.ErrReportLimit {
			return nil, Fail("REPORT_SELECTION_TOO_LARGE", "select at most 100 findings explicitly", KindUnprocessable)
		}
	} else {
		source, err = s.cfg.Reports.CampaignReportSnapshot(admission, campaign)
	}
	if err != nil {
		return nil, reportError(err)
	}
	if source == nil {
		return nil, Fail("NOT_FOUND", "campaign not found", KindNotFound)
	}
	safe, err := safeReportSnapshot(admission, *source, campaign)
	if err != nil {
		return nil, reportError(err)
	}
	inputs, err := llmReportInputs(safe, in)
	if err != nil {
		return nil, err
	}
	input, _ := json.Marshal(inputs)
	if len(input) > 60<<10 {
		return nil, Fail("REPORT_INPUT_TOO_LARGE", "prepared report input exceeds 60 KiB", KindUnprocessable)
	}
	if validator, ok := generator.(reportInputValidator); ok {
		if err := validator.ValidateReportInput(inputs); err != nil {
			return nil, err
		}
	}
	now := time.Now().UTC()
	prompt := triage.EvidenceSystemPrompt + triage.BuildReportPrompt(nil)
	r := model.LLMReport{ID: uuid.NewString(), CampaignID: campaign, Status: "queued", Advisory: true,
		Selected: len(inputs), SourceAsOf: safe.AsOf, CreatedAt: now, UpdatedAt: now, DeadlineAt: now.Add(2 * time.Minute),
		InputSHA256: reportHash(input), PromptVersion: "report-v2/" + reportHash([]byte(prompt)), ModelRequested: "unknown",
		KeyHash: keyHash, Fingerprint: fingerprint, Input: input}
	if p, ok := generator.(interface{ ModelIdentity() string }); ok {
		r.ModelRequested = reportText(p.ModelIdentity(), 256)
	}
	return acceptLLM(s, ctx, receiptKey, fingerprint, func(write context.Context) (*model.LLMReport, error) {
		stored, _, err := s.cfg.LLMReports.CreateLLMReport(write, r)
		return stored, err
	}, func(read context.Context) (*model.LLMReport, error) {
		return s.cfg.LLMReports.GetLLMReport(read, r.ID)
	}, func(stored *model.LLMReport) llmWork {
		frozen := *stored
		frozen.Input = append([]byte(nil), stored.Input...)
		return llmWork{kind: "llm_report", id: stored.ID, limit: 2, deadline: stored.DeadlineAt,
			terminal: stored.Status != "queued" && stored.Status != "running",
			queued:   stored.Status == "queued",
			run:      func(job context.Context) { s.runLLMReport(job, frozen, generator) },
			interrupt: func(ctx context.Context, cause error) error {
				finished := *stored
				finished.Status, finished.ErrorCode = "interrupted", "SHUTDOWN"
				if cause == jobruntime.ErrBusy {
					finished.ErrorCode = "LLM_REPORT_BUSY"
				}
				if err := s.cfg.LLMReports.FinishLLMReport(ctx, finished); err != nil {
					return err
				}
				*stored = finished
				return nil
			},
		}
	})
}

// Only a finite route category and controlled status text reach the model.
func llmReportInputs(snapshot model.CampaignReportSnapshot, in model.LLMReportInput) ([]triage.LLMReportInput, error) {
	wanted := map[string]bool{}
	for _, id := range in.FindingIDs {
		wanted[id] = true
	}
	out := []triage.LLMReportInput{}
	for _, f := range snapshot.Findings {
		if len(wanted) > 0 && !wanted[f.ID] {
			continue
		}
		out = append(out, triage.LLMReportInput{ID: f.ID, Endpoint: triage.ReportEndpointCategory(f.Endpoint), Type: f.Type, Severity: f.Severity,
			Description: fmt.Sprintf("Formal status: %s; reproduction status: %s; reproduction runs: %d; reproducibility: %.4f; minimized: %t; evidence state: %s; metadata truncated: %t. Raw request/response and vulnerability cause are not supplied.",
				f.Status, f.ReproduceStatus, f.ReproduceRuns, f.Reproducibility, f.Minimized, f.EvidenceState, f.MetadataTruncated)})
	}
	if len(wanted) > 0 && len(out) != len(wanted) {
		return nil, Fail("INVALID_SELECTION", "all selected findings must belong to the campaign snapshot", KindUnprocessable)
	}
	if len(out) == 0 {
		return nil, Fail("EMPTY_SELECTION", "the report requires at least one finding", KindUnprocessable)
	}
	if len(out) > 100 {
		return nil, Fail("REPORT_SELECTION_TOO_LARGE", "select at most 100 findings explicitly", KindUnprocessable)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func reportHash(data []byte) string { h := sha256.Sum256(data); return hex.EncodeToString(h[:]) }

// Completed reports and their history remain readable without a configured model.
func (s *AnalysisService) LLMReport(ctx context.Context, id string) (*model.LLMReport, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if s.cfg.LLMReports == nil {
		return nil, Fail("UNAVAILABLE", "LLM report storage is unavailable", KindUnavailable)
	}
	r, err := s.cfg.LLMReports.GetLLMReport(ctx, id)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, Fail("NOT_FOUND", "LLM report not found", KindNotFound)
	}
	return r, nil
}

func (s *AnalysisService) LLMReportHistory(ctx context.Context, campaign string, limit, offset int) ([]model.LLMReport, error) {
	if err := ValidatePage(limit, offset); err != nil {
		return nil, err
	}
	campaign, err := NormalizeID(campaign)
	if err != nil {
		return nil, err
	}
	if _, err := s.campaigns.Campaign(ctx, campaign); err != nil {
		return nil, err
	}
	if s.cfg.LLMReports == nil {
		return nil, Fail("UNAVAILABLE", "LLM report storage is unavailable", KindUnavailable)
	}
	return s.cfg.LLMReports.ListLLMReports(ctx, campaign, limit, offset)
}

// SQL cancellation wins races with completion; another process observes it too.
func (s *AnalysisService) CancelLLMReport(ctx context.Context, id string) (*model.LLMReport, error) {
	// Storage and the live cancellation registry must address the same UUID.
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if _, err := s.LLMReport(ctx, id); err != nil {
		return nil, err
	}
	r, err := s.cfg.LLMReports.CancelLLMReport(ctx, id)
	if err == nil {
		s.coordinator.Tasks.CancelTask("llm_report", id)
	}
	return r, err
}

// Persistence retries never repeat generation; restart recovery handles uncertainty.
func (s *AnalysisService) finishLLMReport(r model.LLMReport) {
	_ = completion.Retry(s.coordinator.Tasks.CompletionContext(), func(ctx context.Context) error {
		return s.cfg.LLMReports.FinishLLMReport(ctx, r)
	}, s.cfg.OnBackgroundError)
}

// The worker performs exactly one attempt; network failure may have an unknown outcome.
func (s *AnalysisService) runLLMReport(ctx context.Context, r model.LLMReport, generator ReportGenerator) {
	r.Status, r.ErrorCode = "interrupted", "SHUTDOWN"
	finalize := true
	defer func() {
		if recover() != nil {
			contract.ReportPanic(s.cfg.OnBackgroundError, "LLM report")
			r.Status, r.ErrorCode, r.Content = "failed", "INTERNAL_ERROR", ""
		}
		if finalize {
			s.finishLLMReport(r)
		}
	}()
	claimed, err := s.cfg.LLMReports.ClaimLLMReport(ctx, r.ID)
	// A definite lost claim cannot finalize another worker's report.
	if err == nil && !claimed {
		finalize = false
		return
	}
	if err != nil {
		if ctx.Err() == nil {
			r.ErrorCode = "STORAGE_UNAVAILABLE"
		}
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Observe cancellation accepted by a different process using the same database.
	done := make(chan struct{})
	defer func() { cancel(); <-done }()
	go func() {
		defer close(done)
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				read, stop := context.WithTimeout(ctx, 2*time.Second)
				state, err := s.cfg.LLMReports.GetLLMReport(read, r.ID)
				stop()
				if err != nil || state == nil || state.Status != "running" {
					cancel()
					return
				}
			}
		}
	}()
	var inputs []triage.LLMReportInput
	if reportHash(r.Input) != r.InputSHA256 || json.Unmarshal(r.Input, &inputs) != nil {
		r.Status, r.ErrorCode = "failed", "INVALID_REPORT_INPUT"
		return
	}
	if ctx.Err() != nil {
		return
	}
	if p, ok := generator.(interface{ ModelIdentity() string }); ok && reportText(p.ModelIdentity(), 256) != r.ModelRequested {
		r.Status, r.ErrorCode = "failed", "LLM_MODEL_MISMATCH"
		return
	}
	// Reports share model capacity with direct, MCP and batch finding analysis.
	callCtx, release, err := s.beginAnalysisTask(ctx)
	if err != nil {
		r.Status, r.ErrorCode = "failed", analysisFailureCode(err)
		return
	}
	defer release()
	r.OutcomeUnknown = true
	content, err := generator.GenerateReport(callCtx, inputs)
	if err != nil {
		r.Status, r.ErrorCode = "failed", "LLM_REPORT_FAILED"
		if failure := PublicError(err); failure.Code != "OPERATION_FAILED" {
			r.ErrorCode = failure.Code
		}
		if ctx.Err() != nil {
			r.Status, r.ErrorCode = "interrupted", analysisFailureCode(ctx.Err())
		}
		return
	}
	r.OutcomeUnknown = false
	if len(content) > 32<<10 || !utf8.ValidString(content) || strings.TrimSpace(content) == "" || strings.IndexFunc(content, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' }) >= 0 {
		r.Status, r.ErrorCode = "failed", "INVALID_LLM_REPORT"
		return
	}
	r.Status, r.ErrorCode, r.Content, r.ModelUsed = "succeeded", "", content, r.ModelRequested
}

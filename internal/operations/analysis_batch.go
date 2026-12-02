package operations

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"sort"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/completion"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/contract"
	"ffuuzz/internal/operations/jobruntime"
)

// BatchStore owns durable work, not an operation_requests acceptance receipt.
type BatchStore interface {
	CreateBatch(context.Context, model.AnalysisJob, model.AnalysisBatchInput, string, string) (*model.AnalysisJob, bool, error)
	GetBatch(context.Context, string) (*model.AnalysisJob, error)
	ListBatches(context.Context, string, int, int) ([]model.AnalysisJob, error)
	BatchItems(context.Context, string, int, int) ([]model.AnalysisJobItem, error)
	ClaimBatchItem(context.Context, string) (*model.AnalysisJobItem, error)
	FinishBatchItem(context.Context, string, int, string, string, bool) error
	StopBatch(context.Context, string, string, string, bool) (*model.AnalysisJob, error)
}

type batchReceiptLookup interface {
	LookupAnalysisBatch(context.Context, string, string) (*model.AnalysisJob, error)
}

type batchAnalysisKey struct{}
type batchAnalysisLink struct {
	JobID   string
	Ordinal int
}

var batchRequestKey = regexp.MustCompile(`^[A-Za-z0-9_.:-]{8,128}$`)

func (s *AnalysisService) BatchJob(ctx context.Context, id string) (*model.AnalysisJob, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if s.cfg.BatchJobs == nil {
		return nil, Fail("UNAVAILABLE", "durable analysis storage is unavailable", KindUnavailable)
	}
	j, err := s.cfg.BatchJobs.GetBatch(ctx, id)
	if err != nil {
		return nil, err
	}
	if j == nil {
		return nil, Fail("NOT_FOUND", "analysis job not found", KindNotFound)
	}
	return j, nil
}
func (s *AnalysisService) BatchJobs(ctx context.Context, campaign string, limit, offset int) ([]model.AnalysisJob, error) {
	if err := ValidatePage(limit, offset); err != nil {
		return nil, err
	}
	campaign, err := NormalizeID(campaign)
	if err != nil {
		return nil, err
	}
	if s.cfg.BatchJobs == nil {
		return nil, Fail("UNAVAILABLE", "durable analysis storage is unavailable", KindUnavailable)
	}
	if s.cfg.Campaigns == nil {
		return nil, Fail("UNAVAILABLE", "campaign storage is unavailable", KindUnavailable)
	}
	c, err := s.cfg.Campaigns.GetByID(ctx, campaign)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, Fail("NOT_FOUND", "campaign not found", KindNotFound)
	}
	return s.cfg.BatchJobs.ListBatches(ctx, campaign, limit, offset)
}
func (s *AnalysisService) BatchJobItems(ctx context.Context, id string, limit, offset int) ([]model.AnalysisJobItem, error) {
	if err := ValidatePage(limit, offset); err != nil {
		return nil, err
	}
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if _, err := s.BatchJob(ctx, id); err != nil {
		return nil, err
	}
	return s.cfg.BatchJobs.BatchItems(ctx, id, limit, offset)
}

// The optional key preserves legacy callers; modern callers supply a stable key.
func (s *AnalysisService) StartAnalysisBatch(ctx context.Context, campaign, key string, in model.AnalysisBatchInput) (*model.AnalysisJob, error) {
	return s.startAnalysisBatch(ctx, campaign, key, in, "")
}
func (s *AnalysisService) startAnalysisBatch(ctx context.Context, campaign, key string, in model.AnalysisBatchInput, parent string) (*model.AnalysisJob, error) {
	campaign, err := NormalizeID(campaign)
	if err != nil {
		return nil, err
	}
	if s.cfg.BatchJobs == nil || s.cfg.AnalysisHistory == nil {
		return nil, Fail("UNAVAILABLE", "durable analysis storage is unavailable", KindUnavailable)
	}
	if key == "" {
		key = uuid.NewString()
	}
	if !batchRequestKey.MatchString(key) {
		return nil, Fail("INVALID_IDEMPOTENCY_KEY", "Idempotency-Key must contain 8–128 ASCII letters, digits, dots, underscores, colons or hyphens", KindInvalid)
	}
	if in.Mode == "" {
		in.Mode = "missing"
	}
	if in.Mode != "missing" && in.Mode != "reanalyze" {
		return nil, Fail("INVALID_MODE", "mode must be missing or reanalyze", KindUnprocessable)
	}
	if len(in.FindingIDs) > 10000 {
		return nil, Fail("BATCH_TOO_LARGE", "select at most 10000 findings", KindUnprocessable)
	}
	// Canonical selection makes equivalent retries independent of caller order.
	in.FindingIDs = append([]string(nil), in.FindingIDs...)
	for i := range in.FindingIDs {
		normalized, err := NormalizeID(in.FindingIDs[i])
		if err != nil {
			return nil, err
		}
		in.FindingIDs[i] = normalized
	}
	sort.Strings(in.FindingIDs)
	for i := 1; i < len(in.FindingIDs); i++ {
		if in.FindingIDs[i] == in.FindingIDs[i-1] {
			return nil, Fail("INVALID_SELECTION", "finding IDs must be distinct", KindUnprocessable)
		}
	}
	fingerprint := in.Fingerprint(parent)
	h := sha256.Sum256([]byte(campaign + "\n" + key))
	keyHash := hex.EncodeToString(h[:])
	receiptKey := "batch:" + keyHash
	if value, found, err := s.pendingLLM(ctx, receiptKey, fingerprint); found {
		if err != nil {
			return nil, err
		}
		return value.(*model.AnalysisJob), nil
	}
	// Read accepted receipts before consulting mutable campaign/profile settings.
	if lookup, ok := s.cfg.BatchJobs.(batchReceiptLookup); ok {
		previous, err := lookup.LookupAnalysisBatch(ctx, keyHash, fingerprint)
		if err != nil || previous != nil {
			return previous, err
		}
	}
	admission, finish, err := s.coordinator.Tasks.Begin(ctx, "llm_acceptance_request", 16, 20*time.Second)
	if err != nil {
		return nil, jobruntime.TaskError(err, Fail("UNAVAILABLE", "analysis service is shutting down", KindUnavailable), Fail("BUSY", "LLM acceptance capacity reached", KindBusy))
	}
	defer finish()
	ctx = admission
	a, _, err := s.campaignLLMBackend(ctx, campaign)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, Fail("LLM_DISABLED", "LLM analysis is not configured", KindUnavailable)
	}
	backend := freezeAnalyzer(a, campaign)
	now := time.Now().UTC()
	j := model.AnalysisJob{ID: uuid.NewString(), CampaignID: campaign, Status: "queued", Mode: in.Mode, RetryOf: parent, ModelRequested: "unknown", CreatedAt: now, UpdatedAt: now, DeadlineAt: now.Add(10 * time.Minute)}
	j.ModelRequested = backend.model
	return acceptLLM(s, ctx, receiptKey, fingerprint, func(write context.Context) (*model.AnalysisJob, error) {
		stored, _, err := s.cfg.BatchJobs.CreateBatch(write, j, in, keyHash, fingerprint)
		return stored, err
	}, func(read context.Context) (*model.AnalysisJob, error) {
		return s.cfg.BatchJobs.GetBatch(read, j.ID)
	}, func(stored *model.AnalysisJob) llmWork {
		frozen := *stored
		return llmWork{kind: "analysis_batch", id: stored.ID, deadline: stored.DeadlineAt, terminal: stored.Terminal(), queued: stored.Status == "queued",
			run: func(job context.Context) {
				if frozen.ModelRequested != backend.model {
					s.finishAnalysisBatch(frozen.ID, "LLM_MODEL_MISMATCH")
					return
				}
				s.runAnalysisBatch(context.WithValue(job, acceptedAnalysisBackendKey{}, backend), frozen)
			},
			interrupt: func(ctx context.Context, _ error) error {
				finished, err := s.cfg.BatchJobs.StopBatch(ctx, stored.ID, "interrupted", "SHUTDOWN", true)
				if err == nil && finished != nil {
					*stored = *finished
				}
				return err
			},
		}
	})
}

// Retrying is a new explicit effect, preserving permission to reanalyze old successes.
func (s *AnalysisService) RetryAnalysisBatch(ctx context.Context, id, key string) (*model.AnalysisJob, error) {
	j, err := s.BatchJob(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.startAnalysisBatch(ctx, j.CampaignID, key, model.AnalysisBatchInput{Mode: "reanalyze"}, j.ID)
}
func (s *AnalysisService) CancelAnalysisBatch(ctx context.Context, id string) (*model.AnalysisJob, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if s.cfg.BatchJobs == nil {
		return nil, Fail("UNAVAILABLE", "durable analysis storage is unavailable", KindUnavailable)
	}
	// The stop transaction owns existence, cancellation and the returned state.
	j, err := s.cfg.BatchJobs.StopBatch(ctx, id, "cancelled", "CANCELED", false)
	if err != nil {
		return nil, err
	}
	if j == nil {
		return nil, Fail("NOT_FOUND", "analysis job not found", KindNotFound)
	}
	s.coordinator.Tasks.CancelTask("analysis_batch", id)
	return j, nil
}

// Accepted work uses service lifetime; disconnecting or polling cannot cancel it.
func (s *AnalysisService) runAnalysisBatch(ctx context.Context, j model.AnalysisJob) {
	execution := ctx
	finalize := true
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer func() {
		code := "PERSISTENCE_FAILED"
		if recover() != nil {
			code = "INTERNAL_ERROR"
			contract.ReportPanic(s.cfg.OnBackgroundError, "analysis batch")
		} else if s.coordinator.Tasks.Context().Err() != nil {
			code = "SHUTDOWN"
		} else if execution.Err() == context.DeadlineExceeded {
			code = "TIMEOUT"
		}
		if finalize {
			s.finishAnalysisBatch(j.ID, code)
		}
	}()
	// A second process can request cancellation through the same primary DB.
	monitorDone := make(chan struct{})
	defer func() { cancel(); <-monitorDone }()
	go func() {
		defer close(monitorDone)
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		readFailures := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				read, c := context.WithTimeout(ctx, 2*time.Second)
				state, err := s.cfg.BatchJobs.GetBatch(read, j.ID)
				c()
				// Tolerate brief read failures without losing durable Stop monitoring.
				if err != nil {
					readFailures++
					if readFailures < 3 {
						continue
					}
				}
				if err != nil || state == nil || state.CancelRequested || state.Terminal() {
					cancel()
					return
				}
				readFailures = 0
			}
		}
	}()
	for ctx.Err() == nil {
		item, err := s.cfg.BatchJobs.ClaimBatchItem(ctx, j.ID)
		// An idle or competing observer owns no work to interrupt.
		if err == nil && item == nil || err != nil && PublicError(err).Code == "ANALYSIS_BUSY" {
			finalize = false
			return
		}
		if err != nil {
			return
		}
		if j.Mode == "missing" {
			f, err := s.findings.Finding(ctx, item.FindingID)
			if err == nil && (f.LLMAnalysis != nil || len(f.LLMAnalysisJSON) > 0) {
				if s.cfg.BatchJobs.FinishBatchItem(ctx, j.ID, item.Ordinal, "skipped", "ALREADY_ANALYZED", false) != nil {
					return
				}
				continue
			}
		}
		callCtx := context.WithValue(ctx, batchAnalysisKey{}, batchAnalysisLink{j.ID, item.Ordinal})
		_, callErr := s.AnalyzeFinding(callCtx, item.FindingID)
		read, c := context.WithTimeout(s.coordinator.Tasks.CompletionContext(), 5*time.Second)
		// Repeat only the observation of this item, never its model call.
		var items []model.AnalysisJobItem
		readErr := completion.Retry(read, func(attempt context.Context) error {
			var err error
			items, err = s.cfg.BatchJobs.BatchItems(attempt, j.ID, 1, item.Ordinal)
			return err
		}, nil)
		c()
		if readErr != nil || len(items) != 1 {
			return
		}
		if items[0].Status != "running" {
			continue
		}
		// A linked run still running means persistence was uncertain. Fence it;
		// never turn a potentially completed external effect into a known failure.
		if items[0].AnalysisID != "" || callErr == nil {
			return
		}
		code := analysisFailureCode(callErr)
		finish, c := context.WithTimeout(s.coordinator.Tasks.CompletionContext(), 5*time.Second)
		err = s.cfg.BatchJobs.FinishBatchItem(finish, j.ID, item.Ordinal, "failed", code, false)
		c()
		if err != nil {
			return
		}
	}
}

// A known batch outcome is retained until its idempotent terminal write succeeds.
func (s *AnalysisService) finishAnalysisBatch(id, code string) {
	_ = completion.Retry(s.coordinator.Tasks.CompletionContext(), func(write context.Context) error {
		_, err := s.cfg.BatchJobs.StopBatch(write, id, "interrupted", code, true)
		return err
	}, s.cfg.OnBackgroundError)
}

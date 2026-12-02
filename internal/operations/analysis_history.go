package operations

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/completion"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/contract"
	"ffuuzz/internal/operations/jobruntime"
	"ffuuzz/internal/triage"
)

type AnalysisStore interface {
	BeginAnalysis(context.Context, string, model.AnalysisRun) error
	FinishAnalysis(context.Context, model.AnalysisRun) error
	ListAnalyses(context.Context, string, int, int) ([]model.AnalysisRun, error)
	GetAnalysis(context.Context, string, string) (*model.AnalysisRun, error)
}

func (s *AnalysisService) AnalysisInput(ctx context.Context, findingID, analysisID string) (*model.AnalysisRun, error) {
	findingID, err := NormalizeID(findingID)
	if err != nil {
		return nil, err
	}
	analysisID, err = NormalizeID(analysisID)
	if err != nil {
		return nil, err
	}
	if _, err := s.findings.Finding(ctx, findingID); err != nil {
		return nil, err
	}
	if s.cfg.AnalysisHistory == nil {
		return nil, Fail("UNAVAILABLE", "analysis history is unavailable", KindUnavailable)
	}
	r, err := s.cfg.AnalysisHistory.GetAnalysis(ctx, findingID, analysisID)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, Fail("NOT_FOUND", "analysis run not found for this finding", KindNotFound)
	}
	return r, nil
}

func (s *AnalysisService) Analyses(ctx context.Context, id string, limit, offset int) ([]model.AnalysisRun, error) {
	if err := ValidatePage(limit, offset); err != nil {
		return nil, err
	}
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if _, err := s.findings.Finding(ctx, id); err != nil {
		return nil, err
	}
	if s.cfg.AnalysisHistory == nil {
		return nil, Fail("UNAVAILABLE", "analysis history is unavailable", KindUnavailable)
	}
	return s.cfg.AnalysisHistory.ListAnalyses(ctx, id, limit, offset)
}

func (s *AnalysisService) runAnalysis(ctx context.Context, f *model.Finding, prepare func(context.Context) (*model.FindingEvidence, error)) (analysis *model.LLMAnalysis, resultErr error) {
	// One lease owns evidence preparation, inference and the final history write.
	ctx, release, err := s.beginAnalysisTask(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	evidence, err := prepare(ctx)
	if err != nil {
		return nil, err
	}
	if evidence == nil || evidence.State != "ready" {
		return nil, Fail("INSUFFICIENT_EVIDENCE", "finding has no usable candidate observation", KindUnprocessable)
	}
	analyzer := s.backends.defaultAnalyzer()
	if accepted, ok := ctx.Value(acceptedAnalysisBackendKey{}).(frozenAnalysisBackend); ok {
		analyzer = accepted
	}
	input, err := json.Marshal(evidence)
	if err != nil {
		return nil, err
	}
	if len(input) > 128<<10 {
		return nil, Fail("EVIDENCE_TOO_LARGE", "prepared evidence exceeds analysis input limit", KindUnprocessable)
	}
	h := sha256.Sum256(input)
	r := model.AnalysisRun{ID: uuid.NewString(), FindingID: f.ID, Status: "running", StartedAt: time.Now().UTC(), EvidenceSchemaVersion: evidence.SchemaVersion, InputSHA256: hex.EncodeToString(h[:]), PromptVersion: "unknown", ModelRequested: "unknown", Input: input}
	if link, ok := ctx.Value(batchAnalysisKey{}).(batchAnalysisLink); ok {
		r.BatchJobID, r.BatchOrdinal = link.JobID, link.Ordinal
	}
	// Once history is accepted, every analyzer exit owns a terminal outcome.
	accepted := s.cfg.AnalysisHistory == nil
	defer func() {
		if recover() == nil {
			return
		}
		contract.ReportPanic(s.cfg.OnBackgroundError, "finding analysis")
		analysis = nil
		resultErr = Fail("INTERNAL_ERROR", "analysis failed", KindInternal)
		if s.cfg.AnalysisHistory == nil {
			return
		}
		if !accepted {
			resultErr = errors.Join(resultErr, s.interruptUnstartedAnalysis(f.CampaignID, r, resultErr))
			return
		}
		now := time.Now().UTC()
		r.CompletedAt, r.Input = &now, nil
		r.Status, r.ErrorCode, r.Analysis = "failed", "INTERNAL_ERROR", nil
		resultErr = errors.Join(resultErr, s.finishAnalysis(r))
	}()
	if p, ok := analyzer.(interface{ AnalysisIdentity() (string, string) }); ok {
		r.ModelRequested, r.PromptVersion = p.AnalysisIdentity()
	}
	if s.cfg.AnalysisHistory != nil {
		if err := s.cfg.AnalysisHistory.BeginAnalysis(ctx, f.CampaignID, r); err != nil {
			return nil, s.interruptUnstartedAnalysis(f.CampaignID, r, err)
		}
		accepted = true
	}
	var a *model.LLMAnalysis
	callErr := ctx.Err()
	if callErr == nil {
		a, callErr = analyzer.AnalyzeEvidence(ctx, evidence)
	}
	if callErr == nil && a == nil {
		callErr = Fail("LLM_EMPTY", "analysis returned no result", KindBadUpstream)
	}
	// Advisory hypotheses cannot cite fabricated or subsequently modified evidence.
	if callErr == nil {
		a, callErr = prepareAnalysisRootCause(a, input)
	}
	if errors.Is(callErr, triage.ErrInvalidRootCause) {
		callErr = Fail("LLM_INVALID_ROOT_CAUSE", "analysis contains an unsupported error hypothesis", KindBadUpstream)
	}
	var data []byte
	if callErr == nil {
		data, callErr = json.Marshal(a)
		if callErr == nil && len(data) > 128<<10 {
			callErr = Fail("LLM_RESULT_TOO_LARGE", "analysis result exceeds storage limit", KindBadUpstream)
		}
	}
	now := time.Now().UTC()
	r.CompletedAt, r.Input = &now, nil
	if callErr != nil {
		r.Status, r.ErrorCode = "failed", analysisFailureCode(callErr)
	} else {
		r.Status, r.Analysis, r.ModelUsed = "succeeded", a, a.ModelUsed
	}
	if s.cfg.AnalysisHistory != nil {
		// Retain the exact outcome; only the idempotent storage write repeats.
		if err := s.finishAnalysis(r); err != nil {
			return nil, err
		}
	} else if callErr == nil {
		if err := s.cfg.Findings.UpdateLLMAnalysis(ctx, f.ID, data); err != nil {
			return nil, err
		}
	}
	if callErr != nil {
		return nil, callErr
	}
	return a, nil
}

// An uncertain INSERT is reconciled with its frozen ID; the model has not been invoked.
func (s *AnalysisService) interruptUnstartedAnalysis(campaign string, accepted model.AnalysisRun, admissionErr error) error {
	if llmAdmissionRejected(admissionErr) {
		return admissionErr
	}
	terminal := accepted
	now := time.Now().UTC()
	terminal.Status, terminal.ErrorCode, terminal.CompletedAt, terminal.Input = "interrupted", "ACCEPTANCE_FAILED", &now, nil
	err := completion.Retry(s.coordinator.Tasks.CompletionContext(), func(write context.Context) error {
		stored, err := s.cfg.AnalysisHistory.GetAnalysis(write, accepted.FindingID, accepted.ID)
		if err != nil {
			return err
		}
		if stored == nil {
			// Repeating the same receipt INSERT fences a late commit on its unique ID.
			if err := s.cfg.AnalysisHistory.BeginAnalysis(write, campaign, accepted); err != nil {
				if !llmAdmissionRejected(err) {
					return err
				}
				stored, readErr := s.cfg.AnalysisHistory.GetAnalysis(write, accepted.FindingID, accepted.ID)
				if readErr != nil || stored == nil {
					return readErr
				}
			}
		}
		if err := s.cfg.AnalysisHistory.FinishAnalysis(write, terminal); err != nil && PublicError(err).Kind == KindConflict {
			return completion.Permanent(err)
		} else {
			return err
		}
	}, s.cfg.OnBackgroundError)
	return errors.Join(admissionErr, err)
}

// Direct, MCP and batch analyses share one bounded execution lane.
func (s *AnalysisService) beginAnalysisTask(ctx context.Context) (context.Context, func(), error) {
	ctx, release, err := s.coordinator.Tasks.Begin(ctx, "analysis", 8, 0)
	return ctx, release, jobruntime.TaskError(err, Fail("UNAVAILABLE", "analysis service is shutting down", KindUnavailable), Fail("LLM_BUSY", "concurrent analysis capacity reached", KindBusy))
}

var analysisCodePattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

func analysisFailureCode(err error) string {
	if code := PublicError(err).Code; analysisCodePattern.MatchString(code) {
		return code
	}
	return "ANALYSIS_FAILED"
}

// Normal completion and panic recovery persist the same frozen result once.
func (s *AnalysisService) finishAnalysis(r model.AnalysisRun) error {
	return completion.Retry(s.coordinator.Tasks.CompletionContext(), func(write context.Context) error {
		err := s.cfg.AnalysisHistory.FinishAnalysis(write, r)
		if err != nil && PublicError(err).Kind == KindConflict {
			return completion.Permanent(err)
		}
		return err
	}, s.cfg.OnBackgroundError)
}

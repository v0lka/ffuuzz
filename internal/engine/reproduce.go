package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/rs/zerolog"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/triage"
)

const reproducePollInterval = 5 * time.Second

// ReproductionStore exposes only the persistent replay job contract.
type ReproductionStore interface {
	GetByID(context.Context, string) (*model.Finding, error)
	ClaimReproduction(context.Context) (*model.ReproductionAttempt, error)
	CompleteReproduction(context.Context, model.ReproductionAttempt) error
}

// ReproduceWorker polls for ENQUEUED findings and replays them to confirm reproducibility.
type ReproduceWorker struct {
	completions        *completionQueue
	pendingCompletion  string // Owned by the single reproduction worker.
	mlPaused           bool
	embeddings         ml.EmbeddingProvider
	findings           ReproductionStore
	artifacts          ArtifactStore
	artifactReader     VerifiedArtifactReader
	artifactDir        string
	replayClient       *http.Client
	responseBudget     *replayer.ResponseBudget
	logger             zerolog.Logger
	trafficForCampaign func(context.Context, string) (*replayer.TrafficPolicy, func() error, error)
}

// NewReproduceWorker creates a reproduce worker.
func NewReproduceWorker(findings ReproductionStore, artifacts ArtifactStore, artifactDir string, logger zerolog.Logger) *ReproduceWorker {
	return &ReproduceWorker{
		completions: newCompletionQueue(),
		findings:    findings,
		artifacts:   artifacts,
		artifactDir: artifactDir,
		logger:      logger.With().Str("component", "reproduce_worker").Logger(),
	}
}

// Run polls for enqueued reproduce jobs and processes them until ctx is cancelled.
func (w *ReproduceWorker) Run(ctx context.Context) {
	w.logger.Info().Msg("reproduce worker started")
	ticker := time.NewTicker(reproducePollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			w.logger.Info().Msg("reproduce worker stopped")
			return
		case <-ticker.C:
			w.poll(ctx)
		}
	}
}

func (w *ReproduceWorker) poll(ctx context.Context) {
	// Only this worker's terminal receipt blocks another claim; campaigns and
	// artifacts have their own completion owners and runtime retry loop.
	if w.pendingCompletion != "" {
		if err := w.completions.FlushKey(ctx, w.pendingCompletion); err != nil {
			w.logger.Warn().Msg("reproduction completion retry pending")
			return
		}
		w.pendingCompletion = ""
	}
	attempt, err := w.findings.ClaimReproduction(ctx)
	if err != nil {
		w.logger.Error().Err(err).Msg("claim reproduce job failed")
		return
	}
	if attempt != nil {
		w.processJob(ctx, *attempt)
	}
}

// Per-attempt state is private to one worker invocation, never shared by waiters.
type reproductionJob struct {
	*ReproduceWorker
	attempt         model.ReproductionAttempt
	finishTraffic   func() error
	preparedTraffic *replayer.TrafficPolicy
	executionErr    error
}

// Publish one terminal outcome only after all traffic measurements are acknowledged.
func (w *ReproduceWorker) processJob(ctx context.Context, attempt model.ReproductionAttempt) {
	if attempt.Runs <= 0 {
		attempt.Runs = 3
	}
	job := &reproductionJob{ReproduceWorker: w, attempt: attempt}
	job.attempt.Status = model.ReproduceFailed
	job.attempt.Result = model.ReproductionResult{Verdict: "incomplete", Runs: attempt.Runs, ErrorCode: "REPLAY_FAILED"}
	job.evaluate(ctx, attempt.FindingID, attempt.Runs)
	if job.finishTraffic != nil {
		if err := job.finishTraffic(); err != nil {
			job.attempt.Status = model.ReproduceFailed
			job.attempt.Result.ErrorCode = "STATISTICS_UNAVAILABLE"
		}
	}
	completion, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	w.pendingCompletion = "reproduction:" + attempt.ID
	err := w.completions.TryOwned(completion, w.pendingCompletion, func(write context.Context) error { return w.findings.CompleteReproduction(write, job.attempt) }, nil)
	if err != nil {
		w.logger.Error().Err(err).Msg("reproduction completion pending retry")
	} else {
		w.pendingCompletion = ""
	}

}

func (w *reproductionJob) evaluate(ctx context.Context, findingID string, runs int) {
	if runs <= 0 {
		runs = 3
	}

	finding, err := w.findings.GetByID(ctx, findingID)
	if err != nil {
		w.logger.Error().Err(err).Str("finding_id", findingID).Msg("load finding failed")
		w.failJob(ctx, findingID)
		return
	}
	if finding == nil {
		w.logger.Error().Str("finding_id", findingID).Msg("finding not found")
		w.failJob(ctx, findingID)
		return
	}

	// Old queued ML reproductions must not restart paused inference or controls.
	if w.mlPaused && anomaly.IsMLType(finding.Type) {
		w.failJob(ctx, findingID)
		return
	}
	// Load the artifact only after execution admission.
	artifact, err := w.artifacts.GetByFindingID(ctx, findingID)
	if err != nil {
		w.logger.Error().Err(err).Str("finding_id", findingID).Msg("load artifact failed")
		w.failJob(ctx, findingID)
		return
	}
	if artifact == nil || (artifact.State != "" && artifact.State != "READY") {
		w.logger.Error().Str("finding_id", findingID).Msg("artifact not found")
		w.failJob(ctx, findingID)
		return
	}

	// ML comparisons require complete publication identity and integrity metadata.
	if anomaly.IsMLType(finding.Type) && (artifact.State != "READY" || artifact.ID != finding.ArtifactID || artifact.FindingID != finding.ID || artifact.SizeBytes <= 0 || len(artifact.SHA256) != 64) {
		w.failJob(ctx, findingID)
		return
	}

	read := w.artifactReader
	if read == nil {
		read = func(ctx context.Context, path string, size int64, digest string) ([]byte, error) {
			return artifactio.ReadVerified(ctx, w.artifactDir, path, size, digest)
		}
	}
	data, err := read(ctx, artifact.FilePath, artifact.SizeBytes, artifact.SHA256)
	if err != nil {
		w.logger.Error().Err(err).Msg("read artifact file failed")
		w.failJob(ctx, findingID)
		return
	}

	var payload model.ArtifactPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		w.logger.Error().Err(err).Str("finding_id", findingID).Msg("unmarshal artifact payload failed")
		w.failJob(ctx, findingID)
		return
	}
	w.evaluatePayload(ctx, finding, payload, runs)
}

// Both manual and prepared inputs use one evaluator. Only the manual wrapper
// above loads current storage or files; prepared inputs supply their own policy.
func (w *reproductionJob) evaluatePayload(ctx context.Context, finding *model.Finding, payload model.ArtifactPayload, runs int) {
	findingID := finding.ID

	timeout := 10 * time.Second
	if payload.FailureCriterion.TimeoutMs != 0 {
		var err error
		timeout, err = model.RequestTimeout(payload.FailureCriterion.TimeoutMs)
		if err != nil {
			w.logger.Warn().Str("finding_id", findingID).Msg("invalid artifact request timeout")
			w.failJob(ctx, findingID)
			return
		}
	}

	// Replay N times and count reproductions
	rep := replayer.New(w.replayClient, w.logger)
	if w.responseBudget != nil {
		rep.Responses = w.responseBudget
	}
	if w.preparedTraffic != nil {
		rep.Traffic = w.preparedTraffic
	} else if w.trafficForCampaign != nil {
		policy, release, err := w.trafficForCampaign(ctx, finding.CampaignID)
		if err != nil {
			w.logger.Error().Err(err).Str("finding_id", findingID).Msg("load campaign traffic policy failed")
			w.failJob(ctx, findingID)
			return
		}
		w.finishTraffic = release
		rep.Traffic = policy
	}
	baseURL := payload.Target.BaseURL
	session := payload.Session
	if anomaly.IsMLType(finding.Type) {
		w.reproduceML(ctx, finding, payload, rep, timeout, runs)
		return
	}
	if finding.Type == model.FindingTimeout {
		if payload.TimeoutControlSession == nil || payload.MatchedExchangeIndex == nil || payload.FailureCriterion.TimeoutMs <= 0 {
			w.logger.Warn().Str("finding_id", findingID).Msg("timeout artifact has no controlled replay criterion")
			w.failJob(ctx, findingID)
			return
		}
		rules := replayExtractionRules(payload.TimeoutExtractionRules)
		confirmed, evidence, err := triage.NewTriager().ConfirmTimeout(ctx, triage.TimeoutCheck{
			Sequence:  payload.SequenceCriterion,
			Candidate: session, Control: *payload.TimeoutControlSession,
			ExchangeIndex: *payload.MatchedExchangeIndex, Phase: payload.FailureCriterion.TimeoutPhase,
			BaseURL: baseURL, Runs: runs, Timeout: timeout, ExtractionRules: rules,
		}, rep, w.logger)
		w.attempt.Result = reproductionEvidence(evidence)
		if err != nil {
			w.executionErr = err
			w.logger.Warn().Err(err).Str("finding_id", findingID).Msg("controlled timeout reproduction failed")
			w.failJob(ctx, findingID)
			return
		}
		status := reproductionStatus(confirmed, evidence.Verdict)
		w.logger.Info().Str("finding_id", findingID).Int("matched_runs", evidence.MatchedRuns).
			Str("verdict", evidence.Verdict).Msg("controlled timeout reproduction completed")
		w.attempt.Status = model.ReproduceStatus(status)
		return
	}

	if finding.Type == model.FindingServerError {
		if payload.ServerErrorControlSession == nil || payload.MatchedExchangeIndex == nil || payload.FailureCriterion.HTTPStatus < 500 || payload.FailureCriterion.HTTPStatus > 599 || payload.FailureCriterion.TimeoutMs <= 0 {
			w.logger.Warn().Str("finding_id", findingID).Msg("server-error artifact has no controlled replay criterion")
			w.failJob(ctx, findingID)
			return
		}
		rules := replayExtractionRules(payload.ServerErrorExtractionRules)
		confirmed, evidence, err := triage.NewTriager().ConfirmServerError(ctx, triage.ServerErrorCheck{
			Sequence:  payload.SequenceCriterion,
			Candidate: session, Control: *payload.ServerErrorControlSession, ExchangeIndex: *payload.MatchedExchangeIndex,
			HTTPStatus: payload.FailureCriterion.HTTPStatus, BaseURL: baseURL, Runs: runs, Timeout: timeout, ExtractionRules: rules,
		}, rep, w.logger)
		w.attempt.Result = reproductionEvidence(evidence)
		if err != nil {
			w.executionErr = err
			w.logger.Warn().Err(err).Str("finding_id", findingID).Msg("controlled server-error reproduction failed")
			w.failJob(ctx, findingID)
			return
		}
		status := reproductionStatus(confirmed, evidence.Verdict)
		w.logger.Info().Str("finding_id", findingID).Str("verdict", evidence.Verdict).Int("matched_runs", evidence.MatchedRuns).Msg("controlled server-error reproduction completed")
		w.attempt.Status = model.ReproduceStatus(status)
		return
	}
	if anomaly.IsFormalType(finding.Type) {
		if payload.FormalControlSession == nil || payload.FormalAnomalyConfig == nil || payload.MatchedExchangeIndex == nil || payload.FailureCriterion.Type != finding.Type || payload.FailureCriterion.RuleID == "" || payload.FailureCriterion.TimeoutMs <= 0 {
			w.failJob(ctx, findingID)
			return
		}
		rules := replayExtractionRules(payload.FormalExtractionRules)
		confirmed, evidence, err := triage.NewTriager().ConfirmFormal(ctx, triage.FormalCheck{
			Sequence:  payload.SequenceCriterion,
			Candidate: session, Control: *payload.FormalControlSession, ExchangeIndex: *payload.MatchedExchangeIndex,
			Type: finding.Type, RuleID: payload.FailureCriterion.RuleID, Config: *payload.FormalAnomalyConfig,
			BaseURL: baseURL, Runs: runs, Timeout: timeout, ExtractionRules: rules,
		}, rep, w.logger)
		w.attempt.Result = reproductionEvidence(evidence)
		if err != nil {
			w.executionErr = err
			w.failJob(ctx, findingID)
			return
		}
		status := reproductionStatus(confirmed, evidence.Verdict)
		w.logger.Info().Str("finding_id", findingID).Str("verdict", evidence.Verdict).Msg("controlled formal reproduction completed")
		w.attempt.Status = model.ReproduceStatus(status)
		return
	}

	w.failJob(ctx, findingID)
}

// Evaluation records failure locally; the owning attempt performs the single commit.
func (w *reproductionJob) failJob(ctx context.Context, _ string) {
	w.attempt.Status = model.ReproduceFailed
	if w.attempt.Result.Runs == 0 {
		w.attempt.Result.Runs = w.attempt.Runs
	}
	w.attempt.Result.ErrorCode = "REPLAY_FAILED"
	if ctx.Err() != nil {
		w.attempt.Result.ErrorCode = "CANCELED"
	}
}

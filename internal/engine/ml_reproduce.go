package engine

import (
	"context"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"time"
)

// Fresh model checks update reproducibility only, never a formal verdict.
func (w *reproductionJob) reproduceML(ctx context.Context, f *model.Finding, p model.ArtifactPayload, rep *replayer.Replayer, timeout time.Duration, runs int) {
	c := p.ML

	if c == nil || p.FindingID != f.ID || p.CampaignID != f.CampaignID ||
		p.FailureCriterion.Type != f.Type || p.MatchedExchangeIndex == nil ||
		*p.MatchedExchangeIndex != c.ControlIndex || c.ControlIndex < 0 ||
		c.ControlIndex >= len(c.Control.Entries) || c.ControlIndex >= len(p.Session.Entries) ||
		p.SequenceCriterion != nil || p.Minimization != nil || runs < 1 || runs > 20 ||
		c.MaxAgeSeconds < 1 || c.MaxAgeSeconds > 300 || model.SafeMLScore(&c.Score) == nil {
		w.failJob(ctx, f.ID)

		return
	}

	cfg, err := model.ResolveMLConfig(c.Config)

	if err != nil || !cfg.Enabled() ||
		f.Type == model.FindingIsolationForest && (!cfg.IsolationForest.Enabled || c.Score.Detector != "isolation_forest" || *cfg.IsolationForest.Seed != c.Score.Seed || cfg.IsolationForest.TrainingSamples != c.Score.Samples) ||
		f.Type == model.FindingEmbedding && (!cfg.Embeddings.Enabled || c.Score.Detector != "embeddings") {
		w.failJob(ctx, f.ID)

		return
	}

	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)

	defer cancel()

	// A different local model must not silently change a saved condition.

	if f.Type == model.FindingEmbedding {
		if w.embeddings == nil {
			w.failJob(ctx, f.ID)

			return
		}

		id, identityErr := w.embeddings.Identity(ctx)

		if identityErr != nil || id.Model != c.Score.Model || id.Digest != c.Score.ModelDigest || id.Dimension != c.Score.Dimension {
			w.failJob(ctx, f.ID)

			return
		}
	}

	runtime := newMLRuntime(cfg, time.Duration(c.MaxAgeSeconds)*time.Second, w.embeddings)

	rules := replayExtractionRules(c.Rules)
	if rules == nil {
		rules = []replayer.ExtractionRule{}
	}

	matched := 0

	for range runs {
		candidate := p.Session

		candidate.Entries = append([]model.Exchange(nil), candidate.Entries[:c.ControlIndex+1]...)

		results, replayErr := rep.ReplayIsolatedSession(ctx, candidate, p.Target.BaseURL, timeout, rules)

		if replayErr != nil || ctx.Err() != nil || len(results) != len(candidate.Entries) {
			w.executionErr = replayErr
			model.ReleaseExchangeResults(results)
			w.failJob(ctx, f.ID)

			return
		}

		// Release prefix responses before scoring, then end this attempt's candidate lease.
		result := results[c.ControlIndex]
		results[c.ControlIndex] = model.ExchangeResult{}
		model.ReleaseExchangeResults(results)
		i, e := runtime.evaluate(ctx, c.Control, c.ControlIndex, result, p.Target.BaseURL, timeout, rules, c.StopRedirect, newControlReplayFactory(rep))
		result.Release()

		score := i

		if f.Type == model.FindingEmbedding {
			score = e
		}

		if score.ScopeSHA256 != c.Score.ScopeSHA256 || score.AlgorithmVersion != c.Score.AlgorithmVersion || score.FeatureSchemaVersion != c.Score.FeatureSchemaVersion || score.Seed != c.Score.Seed || score.State != "ready" || score.Score == nil ||
			f.Type == model.FindingEmbedding && (score.Model != c.Score.Model || score.ModelDigest != c.Score.ModelDigest || score.Dimension != c.Score.Dimension) {
			w.failJob(ctx, f.ID)

			return
		}

		// Refit healthy controls, but preserve the original effective threshold.
		if *score.Score > c.Score.Threshold {
			matched++
		}
	}

	state := string(model.ReproduceNotReproduced)

	if matched > runs/2 {
		state = string(model.ReproduceConfirmed)
	}

	w.attempt.Status = model.ReproduceStatus(state)
	w.attempt.Result = model.ReproductionResult{Verdict: "not_reproduced", Runs: runs, CompletedRuns: runs, MatchedRuns: matched}
	if matched > runs/2 {
		w.attempt.Result.Verdict = "confirmed"
	}
}

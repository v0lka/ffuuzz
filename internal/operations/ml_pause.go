package operations

import "ffuuzz/internal/model"

// Pausing execution keeps previous scores, models and review history readable.
func mlPausedError() error {
	return Fail("ML_PAUSED", "ML is paused; disable ML settings before starting the campaign", KindConflict)
}

func mlOfflinePausedError() error {
	return Fail("ML_PAUSED", "offline ML training, triage and clustering are paused", KindConflict)
}

func (s *CampaignService) validateMLPause(cfg model.CampaignConfig) error {
	if s.cfg.MLPaused && cfg.ML.Enabled() {
		return mlPausedError()
	}
	return nil
}

func isMLFinding(kind model.FindingType) bool {
	return kind == model.FindingIsolationForest || kind == model.FindingEmbedding
}

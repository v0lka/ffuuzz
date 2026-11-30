package engine

import (
	"context"
	"encoding/json"
	"errors"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
)

// Streaming keeps the retained corpus outside application and transport responses.
type RunInputStore interface {
	SaveRunInputs(context.Context, string, string, json.RawMessage, func(func(model.RecordingSession) error) error) error
	ReadRunInputs(context.Context, string, string, model.StorageLimits, func(model.RecordingSession) error) (*model.CampaignRunInputs, error)
}

// Production wiring explicitly supplies both storage and corpus bounds.
func WithRunInputs(store RunInputStore, limits model.StorageLimits) EngineOption {
	return func(e *Engine) { e.runInputs = store; e.inputLimits = limits }
}

// Repeating freezes old inputs into a new execution; editable campaign settings stay intact.
func (e *Engine) RepeatCampaignRun(ctx context.Context, campaign *model.Campaign, runID string) error {
	if e.runInputs == nil {
		return model.ErrRunInputsUnavailable
	}
	inputs, err := e.runInputs.ReadRunInputs(ctx, campaign.ID, runID, e.inputLimits, nil)
	if err != nil {
		return err
	}
	if inputs.Version != model.CampaignRunInputVersion || inputs.Run.ConfigVersion != model.CampaignRunConfigVersion || inputs.Run.AlgorithmVersion != model.CampaignRunAlgorithmVersion {
		return model.ErrIncompatibleRun
	}
	// Input compatibility does not promise identical detectors or mutation implementations.
	if inputs.Run.Build == nil || e.build == nil || inputs.Run.Build.SourceSHA256 == "" || e.build.SourceSHA256 == "" {
		e.logger.Warn().Str("source_run_id", runID).Msg("repeat build identity is unknown; results may differ")
	} else if inputs.Run.Build.SourceSHA256 != e.build.SourceSHA256 || inputs.Run.Build.GoVersion != e.build.GoVersion {
		e.logger.Warn().Str("source_run_id", runID).Msg("repeat uses a different build; results may differ")
	}
	copy := *campaign
	copy.Config = inputs.Run.Config
	copy.RecordingIDs = append([]string(nil), inputs.Run.RecordingIDs...)
	return e.startCampaign(ctx, &copy, inputs)
}

func (e *Engine) retainedSource(ctx context.Context, run *model.CampaignRun, visit func(model.RecordingSession) error) (corpus.Source, json.RawMessage, error) {
	if e.runInputs == nil {
		return nil, nil, model.ErrRunInputsUnavailable
	}
	snapshot, err := corpus.NewSnapshot(e.inputLimits)
	if err != nil {
		return nil, nil, err
	}
	inputs, err := e.runInputs.ReadRunInputs(ctx, run.CampaignID, run.SourceRunID, e.inputLimits, func(session model.RecordingSession) error {
		if err := snapshot.Append(ctx, session); err != nil {
			return err
		}
		return visit(session)
	})
	if err == nil && (inputs.Version != model.CampaignRunInputVersion || inputs.Run.Seed != run.Seed || snapshot.Digest() != inputs.Run.CorpusSHA256) {
		err = corpus.ErrSnapshotCorrupt
	}
	if err != nil {
		_ = snapshot.Close()
		return nil, nil, err
	}
	snapshot.Seal()
	return snapshot, inputs.Plan, nil
}

func (e *Engine) retainRunInputs(ctx context.Context, run *model.CampaignRun, prepared *preparedRun) error {
	if _, err := run.Config.Reproducibility.Duration(); err != nil {
		return err
	}
	if !run.Config.Reproducibility.RetainInputs {
		return e.campaigns.PrepareRun(ctx, run.ID, prepared.source.Digest())
	}
	if e.runInputs == nil {
		return errors.New("run input persistence is unavailable")
	}
	plan, err := prepared.pipeline.LLMPlanSnapshot()
	if err != nil {
		return err
	}
	return e.runInputs.SaveRunInputs(ctx, run.ID, prepared.source.Digest(), plan, func(consume func(model.RecordingSession) error) error {
		for index := range prepared.source.Index() {
			session, release, err := prepared.source.Borrow(ctx, index)
			if err != nil {
				return err
			}
			err = consume(session)
			release()
			if err != nil {
				return err
			}
		}
		return nil
	})
}

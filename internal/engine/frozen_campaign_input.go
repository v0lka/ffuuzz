package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"sync"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

const (
	maxFrozenRecordings = 64
	maxFrozenTargets    = 512
)

func frozenDigest(value string) bool {
	raw, err := hex.DecodeString(value)
	return err == nil && len(raw) == sha256.Size && hex.EncodeToString(raw) == value
}

func frozenID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.String() == value
}

// Validate binding before BeginRun or allocating workers. Only the shared
// application service may supply the reader; recorded input is never authority.
func validateFrozenCampaignInput(campaignID string, recordingIDs []string, config model.CampaignConfig, input model.FrozenCampaignInput) error {
	if !frozenID(campaignID) || input.CampaignID != campaignID || input.Read == nil || !frozenDigest(input.ConfigSHA256) || len(input.RecordingIDs) == 0 || len(input.RecordingIDs) > maxFrozenRecordings || !slices.Equal(recordingIDs, input.RecordingIDs) || len(input.Targets) == 0 || len(input.Targets) > maxFrozenTargets {
		return model.ErrInvalidFrozenCampaignInput
	}
	if (input.SnapshotID == "") != (input.SHA256 == "") || input.SnapshotID != "" && (!frozenID(input.SnapshotID) || !frozenDigest(input.SHA256)) {
		return model.ErrInvalidFrozenCampaignInput
	}
	// A frozen target mask promises verbatim setup and a fixed scheduling mode.
	// Sequence/probe generation can change that promise and is intentionally
	// unavailable until it can preserve the selected setup/target distinction.
	if config.Limits.Workers <= 0 || config.Limits.SequenceShare != 0 || config.Mutations.Sequence || config.Mutations.StateMachine || config.Mutations.DependencyInference || config.Mutations.LLM.Enabled || config.ML.Enabled() {
		return model.ErrInvalidFrozenCampaignInput
	}
	raw, err := json.Marshal(config)
	if err != nil {
		return model.ErrInvalidFrozenCampaignInput
	}
	digest := sha256.Sum256(raw)
	if hex.EncodeToString(digest[:]) != input.ConfigSHA256 {
		return model.ErrInvalidFrozenCampaignInput
	}
	selected := make(map[string]bool, len(input.RecordingIDs))
	for _, id := range input.RecordingIDs {
		if !frozenID(id) || selected[id] {
			return model.ErrInvalidFrozenCampaignInput
		}
		selected[id] = true
	}
	targets := make(map[model.FrozenMutationTarget]bool, len(input.Targets))
	for _, target := range input.Targets {
		if !selected[target.RecordingID] || target.ExchangeIndex < 0 || target.ExchangeIndex >= maxFrozenTargets || targets[target] {
			return model.ErrInvalidFrozenCampaignInput
		}
		targets[target] = true
	}
	return nil
}

// Payloads go directly from verified durable storage into the private sealed
// corpus. Any missing, expired or malformed source fails without a live reload.
func (e *Engine) frozenCampaignSource(ctx context.Context, input model.FrozenCampaignInput, observe func(model.RecordingSession) error) (_ corpus.Source, _ []ExchangeRef, err error) {
	source, err := corpus.NewSnapshot(e.inputLimits)
	if err != nil {
		return nil, nil, err
	}
	ready := false
	defer func() {
		if !ready {
			_ = source.Close()
		}
	}()
	var mu sync.Mutex
	position, exchanges := 0, 0
	selected := make(map[model.FrozenMutationTarget]bool, len(input.Targets))
	resolved := make(map[model.FrozenMutationTarget]ExchangeRef, len(input.Targets))
	for _, target := range input.Targets {
		selected[target] = true
	}
	var callbackErr error
	appendSeed := func(seed model.RecordingSession) error {
		if err := source.Append(ctx, seed); err != nil {
			return err
		}
		return observe(seed)
	}
	appendSession := func(session model.RecordingSession) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if position >= len(input.RecordingIDs) || session.ID != input.RecordingIDs[position] || len(session.Entries) == 0 || len(session.Entries) > maxFrozenTargets-exchanges || session.Kind != model.RecordingIndependent && session.Kind != model.RecordingScenario {
			return model.ErrInvalidFrozenCampaignInput
		}
		if session.Kind == model.RecordingIndependent {
			// Independent recording baskets do not confer setup authority on
			// neighboring requests. Only selected targets become replay cases.
			for index, exchange := range session.Entries {
				target := model.FrozenMutationTarget{RecordingID: session.ID, ExchangeIndex: index}
				if !selected[target] {
					continue
				}
				resolved[target] = ExchangeRef{SessionIdx: len(source.Index()), ExchangeIdx: 0}
				seed := session
				seed.Entries, seed.EntryCount = []model.Exchange{exchange}, 1
				if err := appendSeed(seed); err != nil {
					return err
				}
			}
		} else {
			for index := range session.Entries {
				target := model.FrozenMutationTarget{RecordingID: session.ID, ExchangeIndex: index}
				if selected[target] {
					resolved[target] = ExchangeRef{SessionIdx: len(source.Index()), ExchangeIdx: index}
				}
			}
			if err := appendSeed(session); err != nil {
				return err
			}
		}
		position++
		exchanges += len(session.Entries)
		return nil
	}
	err = input.Read(ctx, func(session model.RecordingSession) error {
		mu.Lock()
		defer mu.Unlock()
		if callbackErr == nil {
			callbackErr = appendSession(session)
		}
		return callbackErr
	})
	if err != nil {
		return nil, nil, err
	}
	if callbackErr != nil {
		return nil, nil, callbackErr
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if position != len(input.RecordingIDs) {
		return nil, nil, model.ErrInvalidFrozenCampaignInput
	}
	refs := make([]ExchangeRef, len(input.Targets))
	for i, target := range input.Targets {
		ref, exists := resolved[target]
		if !exists {
			return nil, nil, model.ErrInvalidFrozenCampaignInput
		}
		refs[i] = ref
	}
	source.Seal()
	ready = true
	return source, refs, nil
}

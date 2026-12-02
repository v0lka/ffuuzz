package engine

import (
	"context"
	"net/http"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
)

// SessionExecutor owns fresh client state; workers depend only on replay data and budgets.
type SessionExecutor interface {
	ReplayIsolatedSession(context.Context, model.RecordingSession, string, time.Duration, []model.ResponseExtractionRule) ([]model.ExchangeResult, error)
}

// WithReplayClient freezes transport policy; each observation still owns its cookie jar.
// The engine closes this client's idle connections after all replay tasks drain.
func WithReplayClient(client *http.Client) EngineOption {
	return func(e *Engine) {
		if client != nil {
			copyClient := *client
			copyClient.Jar = nil
			e.replayClient = &copyClient
		}
	}
}

// ML controls must retain transport-attempt accounting, including retries and redirects.
type controlReplayFactory func(func(context.Context) error) SessionExecutor

func newControlReplayFactory(rep *replayer.Replayer) controlReplayFactory {
	return func(gate func(context.Context) error) SessionExecutor {
		copyReplay := *rep
		policy := replayer.TrafficPolicy{}
		if rep.Traffic != nil {
			policy = *rep.Traffic
		}
		wait := policy.Wait
		policy.Wait = func(ctx context.Context) error {
			if wait != nil {
				if err := wait(ctx); err != nil {
					return err
				}
			}
			return gate(ctx)
		}
		copyReplay.Traffic = &policy
		return &copyReplay
	}
}

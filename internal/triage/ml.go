package triage

import (
	"context"
	"errors"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

var ErrMLControl = errors.New("clean ML controls unavailable")
var ErrMLInput = errors.New("unsupported ML control prefix")
var ErrMLControlBytes = errors.New("ML control response byte budget exhausted")

const MaxMLControlResponseBytes = 4 << 20

// Each clean prefix runs with a new cookie jar and variable context.
func CollectMLControls(ctx context.Context, control model.RecordingSession, idx int, base string, budget time.Duration, rules []model.ResponseExtractionRule, stopRedirect bool, rep SessionReplayer, logger zerolog.Logger, n int) ([]model.ExchangeResult, error) {
	if idx < 0 || idx >= len(control.Entries) || idx >= 100 || n < 3 || n > 128 || budget < time.Millisecond {
		return nil, ErrMLInput
	}

	for _, ex := range control.Entries[:idx+1] {
		if ex.Request.BodyTruncated {
			return nil, ErrMLInput
		}
	}

	out := make([]model.ExchangeResult, 0, n)
	heldBytes := 0
	// Failed collections transfer no partial reservoir to the caller.
	fail := func(current []model.ExchangeResult, err error) ([]model.ExchangeResult, error) {
		model.ReleaseExchangeResults(current)
		model.ReleaseExchangeResults(out)
		return nil, err
	}

	for range n {
		if err := ctx.Err(); err != nil {
			return fail(nil, err)
		}

		prefix := replayPrefix(control, idx, stopRedirect)

		results, err := rep.ReplayIsolatedSession(ctx, prefix, base, budget, rules)

		if ctx.Err() != nil {
			return fail(results, ctx.Err())
		}
		if err != nil {
			return fail(results, err)
		}

		if len(results) != len(prefix.Entries) {
			return fail(results, ErrMLControl)
		}

		for i, r := range results {
			if r.Exchange.RequestID != prefix.Entries[i].RequestID || !anomaly.CompleteResponse(r) || r.StatusCode < 200 || r.StatusCode >= 400 || r.TimeoutMs != budget.Milliseconds() {
				if r.Err != nil {
					return fail(results, r.Err)
				}
				return fail(results, ErrMLControl)
			}
		}

		// Keep bounded observations only; replay requests are never training data.
		r := results[idx]
		heldBytes += len(r.RespBody)
		for name, values := range r.RespHeaders {
			heldBytes += len(name)
			for _, value := range values {
				heldBytes += len(value)
			}
		}
		if heldBytes > MaxMLControlResponseBytes {
			return fail(results, ErrMLControlBytes)
		}
		// The reservoir owns only this lease; every other prefix response ends here.
		results[idx] = model.ExchangeResult{}
		model.ReleaseExchangeResults(results)
		r.Exchange = model.Exchange{}
		r.RequestBeforeReplay = nil
		out = append(out, r)
	}

	return out, nil
}

package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

// A rapid restart must honor both reduced and increased configured ceilings.
func TestRestartAppliesCurrentRPSWithoutResettingPermits(t *testing.T) {
	for _, adaptive := range []bool{false, true} {
		registry := newCampaignTrafficRegistry(&mockCampaignStore{}, zerolog.Nop())
		registry.global, registry.adaptive = NewLimiter(1000), adaptive
		traffic, release := registry.forCampaign("campaign", 100)
		if err := traffic.policy.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
		checkTrafficRelease(t, release)
		next, releaseNext := registry.forCampaign("campaign", 1)
		if next != traffic || next.limiter.Rate() != 1 {
			t.Fatal("retained pacing ignored the new configuration", adaptive, next.limiter.Rate())
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
		if err := next.policy.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Error("restart emitted a new initial permit", err)
		}
		cancel()
		checkTrafficRelease(t, releaseNext)
		increased, releaseIncreased := registry.forCampaign("campaign", 200)
		if increased.limiter.Rate() != 200 {
			t.Error("new ceiling was not applied", adaptive, increased.limiter.Rate())
		}
		checkTrafficRelease(t, releaseIncreased)
		registry.global.Close()
	}
}

// Changing configuration must preserve an already observed overload pause.
func TestRestartRetunesAdaptiveCeilingAndPreservesBackpressure(t *testing.T) {
	registry := newCampaignTrafficRegistry(&mockCampaignStore{}, zerolog.Nop())
	registry.global, registry.adaptive = NewLimiter(1000), true
	defer registry.global.Close()
	traffic, release := registry.forCampaign("campaign", 100)
	traffic.policy.Completed(replayer.ExchangeResult{RequestSent: true, StatusCode: 429})
	pause := traffic.rate.snapshot().PauseUntil
	checkTrafficRelease(t, release)
	next, releaseNext := registry.forCampaign("campaign", 1)
	if s := next.rate.snapshot(); s.CurrentRPS != 1 || s.CeilingRPS != 1 || s.PauseUntil != pause {
		t.Fatal(s)
	}
	checkTrafficRelease(t, releaseNext)
	increased, releaseIncreased := registry.forCampaign("campaign", 200)
	defer checkTrafficRelease(t, releaseIncreased)
	if s := increased.rate.snapshot(); s.CurrentRPS != 1 || s.CeilingRPS != 200 || s.PauseUntil != pause || increased.limiter.Rate() != 1 {
		t.Fatal("configuration increase discarded backpressure", s)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	if err := increased.policy.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("restart discarded Retry-After", err)
	}
}

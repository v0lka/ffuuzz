package engine

import (
	"context"
	"errors"
	"math"
	"math/rand"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/model"
	"ffuuzz/internal/traffic"
	"github.com/rs/zerolog"
)

func referenceUCB(p *EndpointPlanner) endpoint.Key {
	var best endpoint.Key
	bestScore := math.Inf(-1)
	logN := math.Log(float64(max(p.totalN, 1)))
	for _, k := range p.keys {
		s := p.stats[k]
		score := math.Inf(1)
		if s.n > 0 {
			score = p.weights[k] * (s.rewardSum/float64(s.n) + ucbConstant*math.Sqrt(2*logN/float64(s.n)))
		}
		if score > bestScore {
			bestScore = score
			best = k
		}
	}
	return best
}

func TestAdmissionFailureDoesNotChangeCampaignAndReleasesSlots(t *testing.T) {
	calls := 0
	store := &mockCampaignStore{updateStatusFn: func(context.Context, string, model.CampaignStatus, model.CampaignStatus) (bool, error) {
		calls++
		return false, nil
	}}
	e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop(), WithRuntimeLimits(model.RuntimeLimits{MaxCampaigns: 1, MaxWorkers: 2, RPS: 50}))
	c := &model.Campaign{ID: "test", Status: model.CampaignCreated, RecordingIDs: []string{"seed"}, Config: model.CampaignConfig{Limits: model.CampaignLimits{Workers: 3}}}
	if err := e.StartCampaign(context.Background(), c); !errors.Is(err, model.ErrResourceLimit) {
		t.Fatalf("budget: %v", err)
	}
	if calls != 0 {
		t.Fatal("rejected start changed persisted status")
	}
	c.Config.Limits.Workers = 2
	for range 3 {
		if err := e.StartCampaign(context.Background(), c); err == nil || errors.Is(err, model.ErrResourceLimit) {
			t.Fatalf("failed transition leaked reservation: %v", err)
		}
	}
	if calls != 3 {
		t.Fatal(calls)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.StartCampaign(ctx, c); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestRuntimeReservationsAreAtomic(t *testing.T) {
	r := newRuntimeResources(model.RuntimeLimits{MaxCampaigns: 3, MaxWorkers: 5, RPS: 50})
	var wg sync.WaitGroup
	accepted := make(chan func(), 20)
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := r.reserve(string(rune('a'+i)), 2)
			if err == nil {
				accepted <- release
			} else if !errors.Is(err, model.ErrResourceLimit) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	close(accepted)
	if len(accepted) != 2 {
		t.Fatalf("accepted %d instead of worker ceiling 2", len(accepted))
	}
	for release := range accepted {
		release()
		release()
	}
	if r.workers != 0 || len(r.campaigns) != 0 {
		t.Fatal("reservation leaked")
	}
}

func TestCombinedPacingPreservesBothLimitsAndCancellation(t *testing.T) {
	global := NewLimiter(120)
	defer global.Close()
	var mu sync.Mutex
	var all []time.Time
	per := make([][]time.Time, 3)
	var wg sync.WaitGroup
	for i := range per {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l := NewLimiter(40, global)
			defer l.Close()
			for range 5 {
				if err := l.Acquire(context.Background()); err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				now := time.Now()
				all = append(all, now)
				per[i] = append(per[i], now)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	for i := 1; i < len(all); i++ {
		if all[i].Sub(all[i-1]) < 7*time.Millisecond {
			t.Fatal("global request starts bunched")
		}
	}
	for _, starts := range per {
		for i := 1; i < len(starts); i++ {
			if starts[i].Sub(starts[i-1]) < 23*time.Millisecond {
				t.Fatal("campaign request starts bunched")
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	l := NewLimiter(1, global)
	defer l.Close()
	if err := l.Acquire(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// Compare the optimized selector with the previous map-based formula, including
// tie order, randomized floor selection, disabled keys and changing rewards.
func TestPlannerSelectionMatchesReference(t *testing.T) {
	for _, floor := range []int{0, 2, 5} {
		seeds := performanceSeeds(31)
		overrides := []model.EndpointWeightOverride{{Path: "/endpoint-a", Disabled: true}, {Path: "/endpoint-b", Weight: 2}}
		p, err := NewEndpointPlanner(seeds, overrides, floor, 42)
		if err != nil {
			t.Fatal(err)
		}
		ref, err := NewEndpointPlanner(seeds, overrides, floor, 42)
		if err != nil {
			t.Fatal(err)
		}
		rng := rand.New(rand.NewSource(1))
		for range 1000 {
			var want endpoint.Key
			var under []endpoint.Key
			for _, k := range ref.keys {
				if ref.stats[k].n < int64(floor) {
					under = append(under, k)
				}
			}
			if len(under) > 0 {
				want = under[ref.rng.Intn(len(under))]
			} else {
				want = referenceUCB(ref)
			}
			refs := ref.sessions[want]
			wantRef := refs[ref.rng.Intn(len(refs))]
			ref.stats[want].n++
			ref.totalN++
			got, gotRef := p.Pick()
			if got != want || gotRef != wantRef {
				t.Fatalf("floor=%d got=%v want=%v", floor, got, want)
			}
			delta := rng.Float64() * 5
			p.Reward(got, delta)
			ref.Reward(want, delta)
		}
	}
}

// A later worker-budget option must never replace the application-owned traffic controller.
func TestTrafficControllerOptionOrderCannotSplitProcessBudget(t *testing.T) {
	for _, sharedFirst := range []bool{false, true} {
		shared := traffic.New(1, 10)
		options := []EngineOption{WithRuntimeLimits(model.DefaultRuntimeLimits()), WithTrafficController(shared)}
		if sharedFirst {
			options[0], options[1] = options[1], options[0]
		}
		engine := NewEngine(&mockCampaignStore{}, &mockFindingStore{}, &mockArtifactStore{}, nil, "", zerolog.Nop(), options...)
		if engine.network != shared || engine.traffic.global != shared.Limiter() {
			t.Fatal("options split the process budget")
		}
		_ = shared.Close(context.Background())
	}
}

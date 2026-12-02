package stateful

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"reflect"
	"sync"
	"testing"

	"ffuuzz/internal/model"
)

func explorerFixture(t *testing.T, namespace string) []model.Exchange {
	t.Helper()
	entries := []model.Exchange{
		{RequestID: "same", Request: model.RequestData{Method: "POST", Path: "/items"}, Response: model.ResponseData{Status: 201, Headers: http.Header{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"id":42}`))}},
		{RequestID: "same", Request: model.RequestData{Method: "GET", Path: "/items/42"}, Response: model.ResponseData{Status: 200}},
		{RequestID: "same", Request: model.RequestData{Method: "DELETE", Path: "/items/42"}, Response: model.ResponseData{Status: 204}},
	}
	prepared, _, err := Prepare(context.Background(), entries, namespace)
	if err != nil {
		t.Fatal(err)
	}
	return prepared
}

func successfulProbe(p *Probe, entries []model.Exchange) []Observation {
	s := make([]Observation, len(p.Criterion.Order))
	for i, n := range p.Criterion.Order {
		s[i] = Observation{Step: entries[n].ReplayState.Step, Complete: true, Produced: true, Status: 200}
	}
	return s
}

// Exhaust a finite frontier, preserving dependencies and visiting novel lifecycle transitions.
func TestExplorerSystematicFrontier(t *testing.T) {
	entries := explorerFixture(t, "frontier")
	original := make([]model.Exchange, len(entries))
	for i, ex := range entries {
		original[i] = model.CloneExchange(ex)
	}
	e, err := NewExplorer(model.StateMachineLimits{MaxDepth: 4, MaxStates: 32, MaxTransitions: 64}, 1)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	readAfterDelete := false
	for attempts := 0; attempts < 128 && !e.Finished(); attempts++ {
		p, reason, err := e.Next(context.Background(), entries, 4)
		if err != nil || p == nil {
			t.Fatal("frontier stalled", reason, err)
		}
		key := fmt.Sprintf("%s/%d", p.Criterion.StateTransition.From, p.Criterion.Consumer)
		if seen[key] {
			t.Fatal("observed transition scheduled twice")
		}
		seen[key] = true
		candidate, err := BuildSequence(entries, *p.Criterion)
		if err != nil || len(candidate) > 4 {
			t.Fatal("invalid bounded plan", err)
		}
		idx := len(candidate) - 1
		if _, err := ValidateSequencePair(entries, candidate, idx, p.Criterion); err != nil {
			t.Fatal(err)
		}
		for i, n := range p.Criterion.Order {
			if !reflect.DeepEqual(candidate[i].Request, entries[n].Request) || candidate[i].ReplayState.StopOnFailure != (i < idx) {
				t.Fatal("wire data or prefix policy changed")
			}
		}
		if p.Criterion.Consumer == 1 {
			for _, n := range p.Criterion.Order[:idx] {
				readAfterDelete = readAfterDelete || n == 2
			}
		}
		p.Observe(successfulProbe(p, entries))
		p.Close()
	}
	s := e.Stats()
	if !s.Exhausted || !readAfterDelete || s.InFlight != 0 || s.Observed != len(seen) || s.States > 32 || s.Transitions > 64 || s.RecordedTransitions != 3 || !reflect.DeepEqual(entries, original) {
		t.Fatalf("bounded traversal contract: %+v", s)
	}
}

// A lease is exclusive; retries and duplicate completion callbacks cannot grow without bound.
func TestExplorerLeaseFailureAndCancellation(t *testing.T) {
	for _, failure := range []string{"prefix_status", "unwritten", "wrong_step", "missing_value", "cancelled"} {
		t.Run(failure, func(t *testing.T) {
			entries := explorerFixture(t, failure)
			e, _ := NewExplorer(model.StateMachineLimits{}, 1)
			var first string
			for attempt := 0; attempt < 2; attempt++ {
				p, _, err := e.Next(context.Background(), entries, 8)
				if err != nil || p == nil {
					t.Fatal(err)
				}
				if attempt == 0 {
					first = p.Criterion.StateTransition.From
				} else if p.Criterion.StateTransition.From != first {
					t.Fatal("failed edge was not retried")
				}
				samples := successfulProbe(p, entries)
				switch failure {
				case "prefix_status":
					samples[0].Status = 500
				case "unwritten":
					samples[len(samples)-1].Complete = false
				case "wrong_step":
					samples[len(samples)-1].Step = "another-occurrence"
				case "missing_value":
					samples[0].Produced = false
				case "cancelled":
					samples = nil
				}
				p.Observe(samples)
				p.Close()
				p.Observe(samples)
			}
			s := e.Stats()
			if s.Observed != 0 || s.Incomplete != 2 || s.Abandoned != 1 || s.InFlight != 0 || s.States != 4 {
				t.Fatal("bad prefix advanced the model", s)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if p, _, err := e.Next(ctx, entries, 8); err == nil || p != nil || e.Stats().Scheduled != 2 {
				t.Fatal("cancelled probe was leased")
			}
		})
	}
}

// A rejected action is covered without inventing a successful successor state.
func TestExplorerRejectedTransitionAndMissingProducer(t *testing.T) {
	for _, status := range []int{200, 404, 500} {
		entries := explorerFixture(t, fmt.Sprint(status))
		e, _ := NewExplorer(model.StateMachineLimits{}, 1)
		p, _, _ := e.Next(context.Background(), entries, 8)
		samples := successfulProbe(p, entries)
		samples[len(samples)-1].Status = status
		samples[len(samples)-1].Produced = false
		p.Observe(samples)
		if s := e.Stats(); s.Observed != 1 || s.Successful != 0 || s.States != 4 {
			t.Fatal("unknown producer effects became reachable", s)
		}
	}
}

func TestExplorerConcurrentReservations(t *testing.T) {
	entries := explorerFixture(t, "concurrency")
	e, _ := NewExplorer(model.StateMachineLimits{}, 1)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var probes []*Probe
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, _, err := e.Next(context.Background(), entries, 8)
			if err != nil {
				t.Error(err)
			}
			if p != nil {
				mu.Lock()
				probes = append(probes, p)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	seen := make(map[string]bool)
	for _, p := range probes {
		key := fmt.Sprint(p.key)
		if seen[key] {
			t.Fatal("duplicate concurrent transition")
		}
		seen[key] = true
		p.Observe(successfulProbe(p, entries))
	}
	if len(probes) < 2 || e.Stats().InFlight != 0 || e.Stats().Observed != len(probes) {
		t.Fatal("reservation accounting failed", e.Stats())
	}
}

// Every graph and retry stays inside campaign-wide ceilings, including unsupported models.
func TestExplorerBudgetsAndUnsupportedRecordings(t *testing.T) {
	entries := explorerFixture(t, "budgets")
	for _, limits := range []model.StateMachineLimits{{MaxStates: 1}, {MaxTransitions: 3}, {MaxDepth: 1}} {
		e, _ := NewExplorer(limits, 1)
		if p, _, err := e.Next(context.Background(), entries, 0); p != nil || err != nil || !e.Finished() {
			t.Fatal("budget did not stop traversal", e.Stats(), err)
		}
	}
	for _, limits := range []model.StateMachineLimits{{MaxStates: 257}, {MaxTransitions: 1025}, {MaxDepth: 33}, {MaxModels: 33}, {MaxDepth: -1}} {
		if _, err := NewExplorer(limits, 1); err == nil {
			t.Fatal("invalid ceiling accepted")
		}
	}
	e, _ := NewExplorer(model.StateMachineLimits{MaxModels: 1}, 2)
	p, _, _ := e.Next(context.Background(), entries, 8)
	p.Close()
	other := explorerFixture(t, "separate-model")
	if p, reason, _ := e.Next(context.Background(), other, 8); p != nil || reason != "model_limit" || !e.Stats().LimitReached {
		t.Fatal("models escaped the campaign limit")
	}
	entries[0].Response.Status = 500
	u, _ := NewExplorer(model.StateMachineLimits{}, 1)
	if p, reason, _ := u.Next(context.Background(), entries, 8); p != nil || reason != "unsupported_recording" || !u.Finished() {
		t.Fatal("failed recording became model knowledge")
	}
}

// An artifact is replayable without the explorer, but all structural metadata is checked.
func TestExplorationProofRejectsTampering(t *testing.T) {
	for _, kind := range []string{"from", "version", "action", "requirements", "wire", "prefix_policy", "source_policy", "early_target"} {
		t.Run(kind, func(t *testing.T) {
			entries := explorerFixture(t, kind)
			e, _ := NewExplorer(model.StateMachineLimits{}, 1)
			p, _, _ := e.Next(context.Background(), entries, 8)
			defer p.Close()
			c := p.Criterion
			candidate, err := BuildSequence(entries, *c)
			if err != nil {
				t.Fatal(err)
			}
			idx := len(candidate) - 1
			switch kind {
			case "from":
				c.StateTransition.From = "invented"
			case "version":
				c.StateTransition.Version = 2
			case "action":
				c.StateTransition.Action = 2
			case "requirements":
				c.Order = []int{1}
				candidate = candidate[:1]
				idx = 0
			case "wire":
				candidate[idx].Request.Query = "unrelated=edit"
			case "prefix_policy":
				candidate[0].ReplayState.StopOnFailure = false
			case "source_policy":
				candidate[0].ReplayState.ExpectedSources = nil
			case "early_target":
				idx = 0
			}
			if _, err := ValidateSequencePair(entries, candidate, idx, c); err == nil {
				t.Fatal("tampered exploration proof accepted")
			}
		})
	}
}

// Producing a string ID cannot establish a state needed by a numeric JSON consumer.
func TestExplorationProducerReadyPreservesNumericContracts(t *testing.T) {
	entries := []model.Exchange{{ReplayState: &model.ReplayState{Step: "producer", ExpectedSources: []model.ValueRef{{Location: "json", Key: "/id"}}}},
		{ReplayState: &model.ReplayState{Step: "consumer", Bindings: []model.ValueBinding{{ProducerStep: "producer", Source: model.ValueRef{Location: "json", Key: "/id"}, Target: model.ValueRef{Location: "json", Key: "/item_id"}, RecordedValue: "42", TargetType: "number"}}}}}
	r, err := NewRuntime(entries)
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"id":"1001"}`, `{"id":1001}`} {
		r.Capture("producer", model.ResponseData{Status: 200, Headers: http.Header{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(body))})
		if r.ProducerReady("producer") != (body == `{"id":1001}`) {
			t.Fatal("numeric consumer accepted a different producer type")
		}
	}
}

package autopilot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/traffic"
)

type trafficReadCounter struct {
	*memoryStore
	tasks, snapshots atomic.Int64
}

func (s *trafficReadCounter) Get(ctx context.Context, id string) (*contract.View, error) {
	s.tasks.Add(1)
	return s.memoryStore.Get(ctx, id)
}

func (s *trafficReadCounter) GetSnapshot(ctx context.Context, taskID, id string) (*contract.Snapshot, error) {
	s.snapshots.Add(1)
	return s.memoryStore.GetSnapshot(ctx, taskID, id)
}

func benchmarkPolicy(b *testing.B, large bool) []byte {
	b.Helper()
	if !large {
		return []byte(fixturePolicy)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(fixturePolicy), &doc); err != nil {
		b.Fatal(err)
	}
	targets := []any{}
	for i := range 32 {
		paths := []string{"/api"}
		for j := range 12 {
			paths = append(paths, fmt.Sprintf("/scope%d/%s", j, strings.Repeat("segment", 16)))
		}
		targets = append(targets, map[string]any{
			"origin": fmt.Sprintf("http://scope%d.test", i), "allow_paths": paths,
			"exclude_paths": []string{}, "methods": []string{"GET"},
		})
	}
	targets[0].(map[string]any)["origin"] = "http://fixture.test"
	doc["targets"] = targets
	raw, err := json.Marshal(doc)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := policy.Parse(raw); err != nil {
		b.Fatal(err)
	}
	return raw
}

// Isolate JSON/validation costs and storage-call counts; these are not SQL throughput measurements.
func BenchmarkTrafficAuthorization(b *testing.B) {
	for _, large := range []bool{false, true} {
		name := "typical"
		if large {
			name = "large"
		}
		b.Run(name, func(b *testing.B) {
			raw := benchmarkPolicy(b, large)
			b.Run("parse", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, err := policy.Parse(raw); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("check", func(b *testing.B) {
				f := foundation(b, true, 1)
				// Configure the fixture before binding; production snapshots stay immutable.
				f.store.mu.Lock()
				snapshot := f.store.snapshots[f.id+f.constraints]
				delete(f.store.snapshots, f.id+f.constraints)
				f.store.mu.Unlock()
				snapshot.Content, snapshot.SHA256 = raw, ""
				if err := f.service.PutSnapshot(context.Background(), snapshot); err != nil {
					b.Fatal(err)
				}
				f.service.budgets = &admissionStore{}
				resource := ownedTraffic(b, f)
				counter := &trafficReadCounter{memoryStore: f.store}
				f.service.store = counter
				ctx, err := f.service.BindTraffic(context.Background(), f.id, resource, nil)
				if err != nil {
					b.Fatal(err)
				}
				guard := traffic.HTTPGuardFromContext(ctx)
				request, _ := http.NewRequest("GET", "http://fixture.test/api", nil)
				counter.tasks.Store(0)
				counter.snapshots.Store(0)
				b.ReportAllocs()
				for b.Loop() {
					if err := guard.Check(ctx, request); err != nil {
						b.Fatal(err)
					}
				}
				b.ReportMetric(float64(counter.tasks.Load())/float64(b.N), "task_reads/op")
				b.ReportMetric(float64(counter.snapshots.Load())/float64(b.N), "snapshot_reads/op")
			})
		})
	}
}

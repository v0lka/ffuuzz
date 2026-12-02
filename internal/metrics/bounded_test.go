package metrics

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

// Concurrent arbitrary labels must preserve totals while respecting the hard cap.
func TestBoundedCounterPreservesTotals(t *testing.T) {
	for _, labels := range [][]string{{"method", "endpoint"}, {"type", "method", "endpoint"}} {
		v := newBoundedCounterVec(prometheus.CounterOpts{Name: "bounded_total", Help: "test"}, labels, 8)
		registry := prometheus.NewRegistry()
		registry.MustRegister(v)
		var workers sync.WaitGroup
		for i := range 1000 {
			workers.Add(1)
			go func() {
				defer workers.Done()
				values := make([]string, len(labels))
				for j := range values {
					values[j] = fmt.Sprintf("label-%d-%d", i, j)
				}
				v.WithLabelValues(values...).Inc()
			}()
		}
		workers.Wait()
		// Oversized labels also aggregate without retaining their contents.
		large := make([]string, len(labels))
		for j := range large {
			large[j] = strings.Repeat("x", maxMetricLabelBytes+1)
		}
		v.WithLabelValues(large...).Inc()
		families, err := registry.Gather()
		if err != nil {
			t.Fatal(err)
		}
		series := families[0].GetMetric()
		var total float64
		for _, metric := range series {
			total += metric.GetCounter().GetValue()
		}
		if len(series) != 9 || total != 1001 {
			t.Fatalf("series=%d total=%v", len(series), total)
		}
	}
}

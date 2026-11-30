package metrics

import (
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"
)

// Keep process-wide label storage bounded; excess events retain their totals.
const maxEndpointSeries = 1024
const maxMetricLabelBytes = 512
const overflowLabel = "__other__"

type boundedCounterVec struct {
	mu       sync.Mutex
	vec      *prometheus.CounterVec
	labels   int
	limit    int
	counters map[[3]string]prometheus.Counter
	overflow prometheus.Counter
}

func newBoundedCounterVec(opts prometheus.CounterOpts, labels []string, limit int) *boundedCounterVec {
	if len(labels) == 0 || len(labels) > 3 || limit < 1 {
		panic("invalid bounded counter configuration")
	}
	return &boundedCounterVec{vec: prometheus.NewCounterVec(opts, labels), labels: len(labels), limit: limit,
		counters: make(map[[3]string]prometheus.Counter)}
}

// Admission covers the complete label tuple, including untrusted methods and types.
func (v *boundedCounterVec) WithLabelValues(values ...string) prometheus.Counter {
	if len(values) != v.labels {
		panic("inconsistent counter label cardinality")
	}
	var key [3]string
	valid := true
	for i, value := range values {
		if len(value) > maxMetricLabelBytes || !utf8.ValidString(value) || value == overflowLabel {
			valid = false
			break
		}
		key[i] = value
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if valid {
		if counter, ok := v.counters[key]; ok {
			return counter
		}
		if len(v.counters) < v.limit {
			// Copy admitted labels so short substrings cannot retain a large HTTP buffer.
			for i := range values {
				key[i] = strings.Clone(key[i])
			}
			counter := v.vec.WithLabelValues(key[:v.labels]...)
			v.counters[key] = counter
			return counter
		}
	}
	// A single overflow tuple bounds series even when every label is attacker-controlled.
	if v.overflow == nil {
		labels := make([]string, v.labels)
		for i := range labels {
			labels[i] = overflowLabel
		}
		v.overflow = v.vec.WithLabelValues(labels...)
	}
	return v.overflow
}

func (v *boundedCounterVec) Describe(ch chan<- *prometheus.Desc) { v.vec.Describe(ch) }
func (v *boundedCounterVec) Collect(ch chan<- prometheus.Metric) { v.vec.Collect(ch) }

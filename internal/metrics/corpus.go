package metrics

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// RecordingCounter reads committed storage state independently of its writers.
type RecordingCounter interface {
	Count(context.Context) (int64, error)
}

var errCorpusCountUnavailable = errors.New("recording count unavailable")

// Corpus state belongs to one runtime; common event counters remain process-wide.
func RegistryWithCorpus(counter RecordingCounter, infrastructure ...Infrastructure) prometheus.Gatherer {
	registry := prometheus.NewRegistry()
	registry.MustRegister(&corpusCollector{counter: counter, desc: prometheus.NewDesc(
		"ffuuzz_corpus_size", "Current number of recording sessions in the corpus; cached for at most one second.", nil, nil),
		success: prometheus.NewDesc("ffuuzz_corpus_collection_success", "Whether the current corpus count could be read.", nil, nil)})
	if len(infrastructure) > 0 && infrastructure[0] != nil {
		registry.MustRegister(newPoolCollector(infrastructure[0]), newQuotaCollector(infrastructure[0]))
	}
	return prometheus.Gatherers{Registry(), registry}
}

type corpusCollector struct {
	counter RecordingCounter
	desc    *prometheus.Desc
	success *prometheus.Desc
	mu      sync.Mutex
	expires time.Time
	count   int64
	err     error
}

func (c *corpusCollector) Describe(ch chan<- *prometheus.Desc) { ch <- c.desc; ch <- c.success }

func (c *corpusCollector) Collect(ch chan<- prometheus.Metric) {
	count, err := c.snapshot()
	if err != nil {
		// A failed read cannot look like an empty corpus or disclose SQL details.
		ch <- prometheus.MustNewConstMetric(c.success, prometheus.GaugeValue, 0)
		return
	}
	ch <- prometheus.MustNewConstMetric(c.success, prometheus.GaugeValue, 1)
	ch <- prometheus.MustNewConstMetric(c.desc, prometheus.GaugeValue, float64(count))
}

func (c *corpusCollector) snapshot() (int64, error) {
	// Coalesce scrapes and cache failures briefly to avoid a database retry storm.
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Now().Before(c.expires) {
		return c.count, c.err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if c.counter == nil {
		c.err = errCorpusCountUnavailable
	} else {
		c.count, c.err = c.counter.Count(ctx)
	}
	if c.err != nil || c.count < 0 {
		c.count, c.err = 0, errCorpusCountUnavailable
	}
	c.expires = time.Now().Add(time.Second)
	return c.count, c.err
}

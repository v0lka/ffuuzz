package metrics

import (
	"context"
	"database/sql"
	"sync"
	"time"

	"ffuuzz/internal/model"
	"github.com/prometheus/client_golang/prometheus"
)

// Infrastructure exposes bounded snapshots, never database connections or commands.
type Infrastructure interface {
	PoolStats() map[string]sql.DBStats
	StorageUsage(context.Context) (model.StorageUsage, error)
}

type poolCollector struct {
	reader                          Infrastructure
	inUse, maxOpen, waits, waitTime *prometheus.Desc
}

func newPoolCollector(reader Infrastructure) *poolCollector {
	desc := func(name, help string) *prometheus.Desc {
		return prometheus.NewDesc("ffuuzz_db_pool_"+name, help, []string{"pool"}, nil)
	}
	return &poolCollector{
		reader:   reader,
		inUse:    desc("in_use", "Connections currently in use."),
		maxOpen:  desc("max_open", "Configured connection limit."),
		waits:    desc("wait_count_total", "Cumulative waits for a database connection."),
		waitTime: desc("wait_seconds_total", "Cumulative time waiting for database connections."),
	}
}
func (c *poolCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.inUse
	ch <- c.maxOpen
	ch <- c.waits
	ch <- c.waitTime
}
func (c *poolCollector) Collect(ch chan<- prometheus.Metric) {
	stats := c.reader.PoolStats()
	// Roles form a fixed label domain; reader-provided names cannot create series.
	for _, role := range []string{"data", "control", "replica"} {
		if s, ok := stats[role]; ok {
			ch <- prometheus.MustNewConstMetric(c.inUse, prometheus.GaugeValue, float64(s.InUse), role)
			ch <- prometheus.MustNewConstMetric(c.maxOpen, prometheus.GaugeValue, float64(s.MaxOpenConnections), role)
			ch <- prometheus.MustNewConstMetric(c.waits, prometheus.CounterValue, float64(s.WaitCount), role)
			ch <- prometheus.MustNewConstMetric(c.waitTime, prometheus.CounterValue, s.WaitDuration.Seconds(), role)
		}
	}
}

type quotaCollector struct {
	reader                                  Infrastructure
	rows, maxRows, bytes, maxBytes, success *prometheus.Desc
	mu                                      sync.Mutex
	expires                                 time.Time
	usage                                   model.StorageUsage
	err                                     error
}

func newQuotaCollector(reader Infrastructure) *quotaCollector {
	desc := func(name, help string) *prometheus.Desc {
		return prometheus.NewDesc("ffuuzz_storage_"+name, help, []string{"budget"}, nil)
	}
	return &quotaCollector{
		reader:   reader,
		rows:     desc("rows", "Current accounted rows."),
		maxRows:  desc("max_rows", "Configured row limit."),
		bytes:    desc("logical_bytes", "Current accounted logical bytes."),
		maxBytes: desc("max_logical_bytes", "Configured logical byte limit."),
		success:  prometheus.NewDesc("ffuuzz_storage_collection_success", "Whether storage quota counters could be read.", nil, nil),
	}
}
func (c *quotaCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.rows
	ch <- c.maxRows
	ch <- c.bytes
	ch <- c.maxBytes
	ch <- c.success
}
func (c *quotaCollector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	if !time.Now().Before(c.expires) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		c.usage, c.err = c.reader.StorageUsage(ctx)
		cancel()
		c.expires = time.Now().Add(time.Second)
	}
	usage, err := c.usage, c.err
	c.mu.Unlock()
	if err != nil {
		ch <- prometheus.MustNewConstMetric(c.success, prometheus.GaugeValue, 0)
		return
	}
	ch <- prometheus.MustNewConstMetric(c.success, prometheus.GaugeValue, 1)
	for _, lane := range []struct {
		name  string
		usage model.StorageBudgetUsage
	}{{"data", usage.StorageBudgetUsage}, {"control_operations", usage.ControlOperations}} {
		ch <- prometheus.MustNewConstMetric(c.rows, prometheus.GaugeValue, float64(lane.usage.Rows), lane.name)
		ch <- prometheus.MustNewConstMetric(c.maxRows, prometheus.GaugeValue, float64(lane.usage.MaxRows), lane.name)
		ch <- prometheus.MustNewConstMetric(c.bytes, prometheus.GaugeValue, float64(lane.usage.Bytes), lane.name)
		ch <- prometheus.MustNewConstMetric(c.maxBytes, prometheus.GaugeValue, float64(lane.usage.MaxBytes), lane.name)
	}
	// Run reservations have a row limit only; a byte capacity of zero would be false.
	ch <- prometheus.MustNewConstMetric(c.rows, prometheus.GaugeValue, float64(usage.RunControls.Rows), "run_controls")
	ch <- prometheus.MustNewConstMetric(c.maxRows, prometheus.GaugeValue, float64(usage.RunControls.MaxRows), "run_controls")
}

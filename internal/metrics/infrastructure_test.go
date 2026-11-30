package metrics

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"ffuuzz/internal/model"
	"github.com/prometheus/client_golang/prometheus"
)

type infrastructureFixture struct {
	calls int
	fail  bool
}

func (*infrastructureFixture) PoolStats() map[string]sql.DBStats {
	return map[string]sql.DBStats{"data": {InUse: 2, MaxOpenConnections: 8, WaitCount: 3, WaitDuration: 2 * time.Second}, "PRIVATE_DSN": {InUse: 1}}
}
func (f *infrastructureFixture) StorageUsage(context.Context) (model.StorageUsage, error) {
	f.calls++
	if f.fail {
		return model.StorageUsage{}, errors.New("PRIVATE_DATABASE_ERROR")
	}
	u := model.StorageUsage{StorageBudgetUsage: model.StorageBudgetUsage{Bytes: 100, Rows: 2, MaxBytes: 200, MaxRows: 4}}
	u.RunControls.Rows = 3
	u.RunControls.MaxRows = 8
	return u, nil
}
func TestInfrastructureMetricsAvailabilityAndCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &infrastructureFixture{}
		registry := RegistryWithCorpus(recordingCountFunc(func(context.Context) (int64, error) { return 0, nil }), f)
		for range 2 {
			rows, err := registry.Gather()
			if err != nil {
				t.Fatal(err)
			}
			found := map[string]bool{}
			for _, row := range rows {
				found[row.GetName()] = true
				for _, metric := range row.Metric {
					for _, label := range metric.Label {
						if strings.Contains(label.GetValue(), "PRIVATE_") {
							t.Fatal("unbounded label escaped")
						}
						if strings.Contains(row.GetName(), "bytes") && label.GetValue() == "run_controls" {
							t.Fatal("invented run-control byte budget")
						}
					}
				}
			}
			for _, name := range []string{"ffuuzz_db_pool_in_use", "ffuuzz_db_pool_wait_seconds_total", "ffuuzz_storage_rows", "ffuuzz_storage_collection_success", "ffuuzz_corpus_collection_success"} {
				if !found[name] {
					t.Fatal("missing metric", name)
				}
			}
		}
		if f.calls != 1 {
			t.Fatal("quota scrapes were not coalesced", f.calls)
		}
		f.fail = true
		time.Sleep(time.Second + time.Nanosecond)
		rows, err := registry.Gather()
		if err != nil {
			t.Fatal("storage error broke unrelated metrics", err)
		}
		for _, row := range rows {
			if row.GetName() == "ffuuzz_storage_rows" {
				t.Fatal("stale quota published as fresh")
			}
			if row.GetName() == "ffuuzz_storage_collection_success" && row.Metric[0].GetGauge().GetValue() != 0 {
				t.Fatal("storage error hidden")
			}
		}
		f.fail = false
		time.Sleep(time.Second + time.Nanosecond)
		if _, err := registry.Gather(); err != nil || f.calls != 3 {
			t.Fatal("quota recovery failed", f.calls, err)
		}
	})
}

// An unrelated invalid collector still uses the strict Prometheus error contract.
func TestCorpusAvailabilityDoesNotMaskRegistryErrors(t *testing.T) {
	reg := prometheus.NewRegistry()
	reg.MustRegister(invalidFixture{})
	if _, err := (prometheus.Gatherers{RegistryWithCorpus(nil), reg}).Gather(); err == nil {
		t.Fatal("unrelated registry failure hidden")
	}
}

type invalidFixture struct{}

func (invalidFixture) Describe(ch chan<- *prometheus.Desc) {
	ch <- prometheus.NewDesc("ffuuzz_invalid_fixture", "fixture", nil, nil)
}
func (invalidFixture) Collect(ch chan<- prometheus.Metric) {
	ch <- prometheus.NewInvalidMetric(prometheus.NewDesc("ffuuzz_invalid_fixture", "fixture", nil, nil), errors.New("fixture failure"))
}

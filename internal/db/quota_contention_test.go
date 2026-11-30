package db

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// Compare independent writers in isolated schemas; production quota triggers stay intact.
func BenchmarkQuotaMixedContention(b *testing.B) {
	for _, guarded := range []bool{false, true} {
		b.Run(fmt.Sprint("quota=", guarded), func(b *testing.B) {
			database := statementQuotaDatabase(b)
			if !guarded {
				for _, table := range []string{"quota_parent", "quota_child"} {
					for _, trigger := range []string{"storage_budget_lock", "storage_budget_insert", "storage_budget_update", "storage_budget_delete"} {
						if _, err := database.Exec("DROP TRIGGER " + trigger + " ON " + table); err != nil {
							b.Fatal(err)
						}
					}
				}
			}
			database.SetMaxOpenConns(16)
			database.SetMaxIdleConns(16)
			var workers, rows, samples atomic.Int64
			latencies := make([]int64, min(b.N, 100000))
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				id := workers.Add(1)
				if _, err := database.Exec("INSERT INTO quota_parent(id,payload) VALUES($1,'mixed traffic')", id); err != nil {
					b.Error(err)
					return
				}
				for pb.Next() {
					start := time.Now()
					if _, err := database.ExecContext(context.Background(), "UPDATE quota_parent SET status='RUNNING' WHERE id=$1", id); err != nil {
						b.Error(err)
						return
					}
					if _, err := database.ExecContext(context.Background(), "INSERT INTO quota_child(id,parent_id,payload) VALUES($1,$2,'evidence')", rows.Add(1), id); err != nil {
						b.Error(err)
						return
					}
					if n := samples.Add(1) - 1; n < int64(len(latencies)) {
						latencies[n] = time.Since(start).Nanoseconds()
					}
				}
			})
			b.StopTimer()
			latencies = latencies[:min(int(samples.Load()), len(latencies))]
			slices.Sort(latencies)
			if len(latencies) > 0 {
				b.ReportMetric(float64(latencies[(len(latencies)-1)*95/100])/1e6, "p95-ms")
			}
		})
	}
}

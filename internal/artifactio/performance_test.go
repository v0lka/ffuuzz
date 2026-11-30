package artifactio

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Attributes the filesystem primitives; this is not a replacement for Write's
// path validation, error cleanup or the end-to-end campaign benchmark.
func BenchmarkDurablePublicationStages(b *testing.B) {
	dir := b.TempDir()
	campaign := filepath.Join(dir, "campaign")
	if err := os.Mkdir(campaign, 0700); err != nil {
		b.Fatal(err)
	}
	parent, err := os.Open(dir)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = parent.Close() }()
	directory, err := os.Open(campaign)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = directory.Close() }()
	data := make([]byte, 16<<10)
	var fileSync, directorySync, parentSync time.Duration
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		path := filepath.Join(campaign, fmt.Sprintf("staging-%d", i))
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := f.Write(data); err != nil {
			_ = f.Close()
			b.Fatal(err)
		}
		start := time.Now()
		err = f.Sync()
		fileSync += time.Since(start)
		if closeErr := f.Close(); err != nil || closeErr != nil {
			b.Fatal(err, closeErr)
		}
		if err := os.Rename(path, path+".json"); err != nil {
			b.Fatal(err)
		}
		start = time.Now()
		err = directory.Sync()
		directorySync += time.Since(start)
		if err != nil {
			b.Fatal(err)
		}
		start = time.Now()
		err = parent.Sync()
		parentSync += time.Since(start)
		if err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(fileSync.Nanoseconds())/float64(b.N), "file-sync-ns/op")
	b.ReportMetric(float64(directorySync.Nanoseconds())/float64(b.N), "directory-sync-ns/op")
	b.ReportMetric(float64(parentSync.Nanoseconds())/float64(b.N), "root-sync-ns/op")
}

func BenchmarkBudgetPublication(b *testing.B) {
	for _, size := range []int{1, 4, 16} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			dir := b.TempDir()
			budget, err := NewBudget(dir, 1<<30, 20000)
			if err != nil {
				b.Fatal(err)
			}
			data := make([]byte, 16<<10)
			items := make([]Publication, size)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				for j := range items {
					items[j] = Publication{Context: context.Background(), Path: fmt.Sprintf("campaign/%d-%d.json", i, j), Data: data}
				}
				for _, err := range budget.WriteBatch(items) {
					if err != nil {
						b.Fatal(err)
					}
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*size), "ns/artifact")
		})
	}
}

package endpoint

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

type catalogueMerger struct {
	*mockMerger
	read  func(context.Context, *CataloguePath, int) (CataloguePage, error)
	merge func(context.Context, Origin, []string, string) (int, error)
}

func (m *catalogueMerger) ReadCataloguePage(ctx context.Context, after *CataloguePath, limit int) (CataloguePage, error) {
	return m.read(ctx, after, limit)
}

func (m *catalogueMerger) MergeRecordings(ctx context.Context, origin Origin, sources []string, target string) (int, error) {
	if m.merge != nil {
		return m.merge(ctx, origin, sources, target)
	}
	return m.mockMerger.MergeRecordings(ctx, origin, sources, target)
}

// Generate only the requested page, regardless of catalogue size.
func generatedCatalogue(total int, path func(int) CataloguePath, read *int) func(context.Context, *CataloguePath, int) (CataloguePage, error) {
	return func(ctx context.Context, after *CataloguePath, limit int) (CataloguePage, error) {
		if err := ctx.Err(); err != nil {
			return CataloguePage{}, err
		}
		if limit < 1 || limit > CataloguePageSize {
			return CataloguePage{}, fmt.Errorf("unbounded page: %d", limit)
		}
		if *read > 0 && (after == nil || compareCatalogue(*after, path(*read-1)) != 0) {
			return CataloguePage{}, errors.New("incorrect exclusive cursor")
		}
		page := CataloguePage{}
		for len(page.Paths) < limit && *read < total {
			page.Paths = append(page.Paths, path(*read))
			(*read)++
		}
		page.More = *read < total
		return page, nil
	}
}

// Sorted paths visit every prefix, sharing exactly one trie node per distinct row.
func catalogueBudgetPath(index int) string {
	var parts []string
	for depth := 16; index > 0; depth-- {
		index--
		left := (1 << depth) - 1
		if index < left {
			parts = append(parts, "a")
		} else {
			parts = append(parts, "b")
			index -= left
		}
	}
	return "/" + strings.Join(parts, "/")
}

func TestRebuildCatalogueStopsReadingAtBudgets(t *testing.T) {
	o := Origin{Scheme: "http", Host: "large.test", Port: 80}
	for _, tc := range []struct {
		reason  string
		path    func(int) CataloguePath
		maxRead int
	}{
		{"origins", func(i int) CataloguePath {
			return CataloguePath{Origin: Origin{Scheme: "http", Host: fmt.Sprintf("%09d.test", i), Port: 80}, Path: "/x"}
		}, maxResolverOrigins + CataloguePageSize},
		{"nodes", func(i int) CataloguePath {
			return CataloguePath{Origin: o, Path: fmt.Sprintf("/%08d/", i) + strings.Repeat("part/", 126) + "end"}
		}, maxResolverNodes/maxResolverSegments + CataloguePageSize},
		{"bytes", func(i int) CataloguePath {
			return CataloguePath{Origin: o, Path: fmt.Sprintf("/%08d", i) + strings.Repeat("x", CataloguePathBytes-9)}
		}, maxCatalogueBytes/CataloguePathBytes + CataloguePageSize},
		{"rows", func(i int) CataloguePath {
			return CataloguePath{Origin: o, Path: catalogueBudgetPath(i)}
		}, maxCatalogueRows},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			read := 0
			m := &catalogueMerger{mockMerger: newMockMerger(), read: generatedCatalogue(1_000_000_000, tc.path, &read)}
			var logs bytes.Buffer
			r := NewResolver(m, zerolog.New(&logs))
			defer func() { _ = r.Close(context.Background()) }()
			err := r.RebuildFromDB(context.Background())
			var partial *PartialCatalogueError
			if !errors.As(err, &partial) || partial.Reason != tc.reason {
				t.Fatal("catalogue truncation was not explicit", err)
			}
			if read > tc.maxRead || len(r.tries) > maxResolverOrigins || r.nodes > maxResolverNodes || partial.Rows > maxCatalogueRows || partial.Bytes > maxCatalogueBytes {
				t.Fatal("catalogue exceeded a budget", read, partial)
			}
			actual := 0
			for _, root := range r.tries {
				actual += root.nodeCount()
			}
			if actual != r.nodes || len(m.getMergeCalls()) != 0 {
				t.Fatal("partial catalogue merged corpus or lost allocation accounting", actual, r.nodes)
			}
			if !strings.Contains(logs.String(), `"reason":"`+tc.reason+`"`) || !strings.Contains(logs.String(), "partial") {
				t.Fatal("partial catalogue lacked a diagnostic", logs.String())
			}
		})
	}
}

func TestRebuildCatalogueRejectsOversizedRowsAndSegments(t *testing.T) {
	for _, tc := range []struct {
		path   CataloguePath
		reason string
	}{
		{CataloguePath{Oversized: true}, "row size"},
		{CataloguePath{Path: strings.Repeat("é", CataloguePathBytes/2+1)}, "row size"},
		{CataloguePath{Path: "/" + strings.Repeat("part/", maxResolverSegments+1)}, "path segments"},
	} {
		m := &catalogueMerger{mockMerger: newMockMerger(), read: func(context.Context, *CataloguePath, int) (CataloguePage, error) {
			return CataloguePage{Paths: []CataloguePath{tc.path}, More: true}, nil
		}}
		r := NewResolver(m, testLogger())
		err := r.RebuildFromDB(context.Background())
		_ = r.Close(context.Background())
		var partial *PartialCatalogueError
		if !errors.As(err, &partial) || partial.Reason != tc.reason || partial.Rows != 0 || r.nodes != 0 {
			t.Fatal("oversized row was silently accepted", err, r.nodes)
		}
	}
}

func TestRebuildCatalogueCanCompleteAtExactRowBudget(t *testing.T) {
	read := 0
	m := &catalogueMerger{mockMerger: newMockMerger(), read: generatedCatalogue(maxCatalogueRows, func(i int) CataloguePath {
		return CataloguePath{Origin: Origin{Scheme: "http", Host: "exact.test", Port: 80}, Path: catalogueBudgetPath(i)}
	}, &read)}
	r := NewResolver(m, testLogger())
	defer func() { _ = r.Close(context.Background()) }()
	if err := r.RebuildFromDB(context.Background()); err != nil || read != maxCatalogueRows || r.nodes != maxCatalogueRows {
		t.Fatal("complete catalogue was reported as truncated", err, read, r.nodes)
	}
}

func TestRebuildCatalogueReadFailureKeepsPublishedIndex(t *testing.T) {
	readErr := errors.New("page unavailable")
	m := &catalogueMerger{mockMerger: newMockMerger()}
	calls := 0
	m.read = func(context.Context, *CataloguePath, int) (CataloguePage, error) {
		calls++
		if calls > 1 {
			return CataloguePage{}, readErr
		}
		return CataloguePage{Paths: []CataloguePath{{Origin: Origin{Host: "new.test"}, Path: "/new"}}, More: true}, nil
	}
	r := NewResolver(m, testLogger())
	defer func() { _ = r.Close(context.Background()) }()
	old := Origin{Scheme: "http", Host: "old.test", Port: 80}
	r.ObservePath(old, "/old")
	if err := r.RebuildFromDB(context.Background()); !errors.Is(err, readErr) {
		t.Fatal("read error disappeared", err)
	}
	if len(r.tries) != 1 || r.tries[old] == nil || r.nodes != 2 || len(m.getMergeCalls()) != 0 {
		t.Fatal("failed rebuild replaced or merged the published catalogue")
	}
}

func TestRebuildCatalogueCancellationReleasesBarriers(t *testing.T) {
	for _, stage := range []string{"before", "during", "close", "merge"} {
		t.Run(stage, func(t *testing.T) {
			entered := make(chan struct{})
			m := &catalogueMerger{mockMerger: newMockMerger(), read: func(ctx context.Context, _ *CataloguePath, _ int) (CataloguePage, error) {
				close(entered)
				<-ctx.Done()
				return CataloguePage{}, ctx.Err()
			}}
			if stage == "merge" {
				m.read = func(context.Context, *CataloguePath, int) (CataloguePage, error) {
					return CataloguePage{Paths: []CataloguePath{{Path: "/api/alpha"}, {Path: "/api/beta"}, {Path: "/api/gamma"}}}, nil
				}
				m.merge = func(ctx context.Context, _ Origin, _ []string, _ string) (int, error) {
					close(entered)
					<-ctx.Done()
					return 0, ctx.Err()
				}
			}
			r := NewResolver(m, testLogger())
			defer func() { _ = r.Close(context.Background()) }()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if stage == "before" {
				cancel()
			}
			done := make(chan error, 1)
			go func() { done <- r.RebuildFromDB(ctx) }()
			if stage != "before" {
				<-entered
				if stage == "close" {
					_ = r.Close(context.Background())
				} else {
					cancel()
				}
			}
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatal("rebuild ignored cancellation", err)
			}
			for i := range r.queues {
				if !r.queues[i].writers.TryAcquire(captureWriters) {
					t.Fatal("canceled rebuild retained a shard barrier")
				}
				r.queues[i].writers.Release(captureWriters)
			}
		})
	}
}

func TestRebuildCatalogueReadsBeforeCascadingMergesAndCanRepeat(t *testing.T) {
	m := &catalogueMerger{mockMerger: newMockMerger()}
	o := Origin{Scheme: "http", Host: "cascade.test", Port: 80}
	var paths []string
	for _, branch := range []string{"alpha", "beta"} {
		for i := range 130 {
			paths = append(paths, fmt.Sprintf("/api/%s/word-%03d", branch, i))
		}
	}
	slices.Sort(paths)
	read := 0
	reader := generatedCatalogue(len(paths), func(i int) CataloguePath { return CataloguePath{Origin: o, Path: paths[i]} }, &read)
	m.read = func(ctx context.Context, after *CataloguePath, limit int) (CataloguePage, error) {
		if len(m.getMergeCalls()) > 0 {
			return CataloguePage{}, errors.New("merge changed an unfinished scan")
		}
		return reader(ctx, after, limit)
	}
	m.mergeErr = errors.New("merge failed")
	r := NewResolver(m, testLogger())
	defer func() { _ = r.Close(context.Background()) }()
	if err := r.RebuildFromDB(context.Background()); !errors.Is(err, m.mergeErr) || read != len(paths) || len(r.tries) != 0 {
		t.Fatal("merge failure published an inconsistent catalogue", err, read)
	}
	m.mergeErr = nil
	for range 2 {
		read = 0
		m.mergeCalls = nil
		if err := r.RebuildFromDB(context.Background()); err != nil {
			t.Fatal(err)
		}
		calls := m.getMergeCalls()
		if len(calls) != 2 || calls[0].TargetPrefix == calls[1].TargetPrefix {
			t.Fatal("cascading merges were lost or repeated", calls)
		}
		if r.nodes != r.tries[o].nodeCount() {
			t.Fatal("repeated rebuild inflated nodes", r.nodes)
		}
	}
}

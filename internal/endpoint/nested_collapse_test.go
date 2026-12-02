package endpoint

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
)

func TestTrieNestedCollapseBelowExistingParameters(t *testing.T) {
	for _, prefix := range []string{"/users/{_}/orders", "/users/{_}/orders/{_}/events"} {
		t.Run(prefix, func(t *testing.T) {
			root := newTrieNode()
			parent := strings.Split(strings.TrimPrefix(prefix, "/"), "/")
			for _, slug := range []string{"alpha", "bravo", "charlie"} {
				root.observe(append(slices.Clone(parent), slug))
			}
			result, found := root.checkCollapse()
			if !found || result.Position != len(parent) || !slices.Equal(result.ParentSegments, parent) {
				t.Fatal("nested parameter was not detected", result, found)
			}
			keys := root.collapse(result.ParentSegments)
			slices.Sort(keys)
			sources, target := collapsedPatterns(result.ParentSegments, keys)
			if target != prefix+"/{_}" || !slices.Equal(sources, []string{prefix + "/alpha", prefix + "/bravo", prefix + "/charlie"}) {
				t.Fatal("nested merge changed literal parent parameters", sources, target)
			}
			if _, again := root.checkCollapse(); again {
				t.Fatal("unchanged nested subtree collapsed twice")
			}
			path := prefix + "/delta"
			if got := root.capturePath(append(slices.Clone(parent), "delta"), path); got != target {
				t.Fatal("future nested captures missed the canonical path", got)
			}
		})
	}
}

// The resolver retains one ordered merge and routes later captures to its target.
func TestResolverNestedCollapseKeepsCanonicalCaptureMapping(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		merger := newMockMerger()
		resolver := NewResolver(merger, testLogger())
		defer func() { _ = resolver.Close(context.Background()) }()
		origin := Origin{Scheme: "https", Host: "nested.invalid", Port: 443}
		var captured []string
		for _, slug := range []string{"alpha", "bravo", "charlie", "delta", "echo"} {
			path := "/users/{_}/orders/" + slug
			if err := resolver.RecordPath(context.Background(), origin, path, func(canonical string) error {
				captured = append(captured, canonical)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		calls := merger.getMergeCalls()
		if len(calls) != 1 || calls[0].Origin != origin || calls[0].TargetPrefix != "/users/{_}/orders/{_}" {
			t.Fatal("nested merge was missing or duplicated", calls)
		}
		sources := slices.Clone(calls[0].SourcePrefixes)
		slices.Sort(sources)
		if !slices.Equal(sources, []string{"/users/{_}/orders/alpha", "/users/{_}/orders/bravo", "/users/{_}/orders/charlie"}) {
			t.Fatal("merge lost its literal nested prefixes", sources)
		}
		if !slices.Equal(captured, []string{"/users/{_}/orders/alpha", "/users/{_}/orders/bravo", "/users/{_}/orders/charlie", "/users/{_}/orders/{_}", "/users/{_}/orders/{_}"}) {
			t.Fatal("captures drifted from the committed merge target", captured)
		}
	})
}

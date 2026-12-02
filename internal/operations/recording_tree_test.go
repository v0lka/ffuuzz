package operations

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

func TestRecordingTreeRootAndSubtreeCounts(t *testing.T) {
	entries := []model.TreeEntry{
		{Scheme: "http", Host: "::1", Port: 80, Path: "/", Count: 2},
		{Scheme: "http", Host: "::1", Port: 80, Path: "/api/users", Count: 3},
		{Scheme: "http", Host: "::1", Port: 80, Path: "/api", Count: 4},
		{Scheme: "http", Host: "::1", Port: 80, Path: "/health", Count: 5},
		{Scheme: "http", Host: "::1", Port: 80, Path: "/api/users", Count: 1},
	}
	before := append([]model.TreeEntry(nil), entries...)
	tree := mustRecordingTree(t, entries)
	want := []RecordingOrigin{{
		Origin: "http://[::1]:80", Scheme: "http", Host: "::1", Port: 80, RecordingCount: 15,
		Paths: []RecordingPath{
			{Segment: "", FullPath: "/", RecordingCount: 2},
			{Segment: "api", FullPath: "/api", RecordingCount: 8, Children: []RecordingPath{{Segment: "users", FullPath: "/api/users", RecordingCount: 4}}},
			{Segment: "health", FullPath: "/health", RecordingCount: 5},
		},
	}}
	if !reflect.DeepEqual(tree, want) {
		t.Fatalf("tree=%+v paths=%+v", tree, tree[0].Paths)
	}
	if !reflect.DeepEqual(entries, before) {
		t.Fatal("tree builder mutated source entries")
	}
	// Counts and ordering do not depend on input iteration order.
	for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
		entries[i], entries[j] = entries[j], entries[i]
	}
	if !reflect.DeepEqual(mustRecordingTree(t, entries), want) {
		t.Fatal("input order changed tree")
	}
}
func TestRecordingTreeOriginsAndPaths(t *testing.T) {
	for _, tc := range []struct{ name, path, want string }{
		{"root", "/", "/"}, {"empty", "", "/"}, {"slashes", "////", "////"},
		{"trailing", "/api/users/", "/api/users/"}, {"escaped", "/a%2Fb/тест", "/a%2Fb/тест"},
		{"repeated", "///api///v1///", "///api///v1///"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := mustRecordingTree(t, []model.TreeEntry{{Scheme: "https", Host: "2001:db8::1", Port: 8443, Path: tc.path, Count: 1}})
			if len(tree) != 1 || tree[0].Origin != "https://[2001:db8::1]:8443" || tree[0].RecordingCount != 1 {
				t.Fatal(tree)
			}
			node := tree[0].Paths[0]
			for len(node.Children) > 0 {
				node = node.Children[0]
			}
			if node.FullPath != tc.want || node.RecordingCount != 1 {
				t.Fatal(node)
			}
		})
	}
	entries := []model.TreeEntry{
		{Scheme: "https", Host: "example.com", Port: 443, Path: "/", Count: 7},
		{Scheme: "http", Host: "example.com", Port: 443, Path: "/", Count: 3},
		{Scheme: "http", Host: "example.com", Port: 80, Path: "/", Count: 2},
		{Scheme: "http", Host: "127.0.0.1", Port: 8080, Path: "/", Count: 1},
	}
	tree := mustRecordingTree(t, entries)
	var origins []string
	for _, origin := range tree {
		origins = append(origins, origin.Origin)
	}
	if !reflect.DeepEqual(origins, []string{"http://127.0.0.1:8080", "http://example.com:80", "http://example.com:443", "https://example.com:443"}) {
		t.Fatal(origins)
	}
}
func TestRecordingTreeMCPContract(t *testing.T) {
	entries := []model.TreeEntry{
		{Scheme: "https", Host: "::1", Port: 443, Path: "/", Count: 2},
		{Scheme: "https", Host: "::1", Port: 443, Path: "/api/users", Count: 3},
	}
	data, err := json.Marshal(endpointOrigins(mustRecordingTree(t, entries)))
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"origin":"https://[::1]:443","recordings":5,"paths":[{"segment":"","path":"/","recordings":2,"children":[]},{"segment":"api","path":"/api","recordings":3,"children":[{"segment":"users","path":"/api/users","recordings":3,"children":[]}]}]}]`
	if string(data) != want {
		t.Fatalf("MCP contract=%s", data)
	}
	for _, entries := range [][]model.TreeEntry{nil, {}} {
		tree := mustRecordingTree(t, entries)
		if tree == nil || len(tree) != 0 {
			t.Fatal("empty tree must be []")
		}
		encoded, err := json.Marshal(endpointOrigins(mustRecordingTree(t, entries)))
		if err != nil || string(encoded) != "[]" {
			t.Fatal(string(encoded), err)
		}
	}
}

// Catalogue identity survives both ordering changes and page boundaries.
func TestRecordingTreePreservesSlashIdentity(t *testing.T) {
	paths := []string{"/api", "/api/", "/a/b", "/a//b", "/", "//"}
	entries := make([]model.TreeEntry, len(paths))
	for i, path := range paths {
		entries[i] = model.TreeEntry{Scheme: "https", Host: "example.test", Port: 443, Path: path, Count: 1}
	}
	forward := mustRecordingTree(t, entries)
	for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
		entries[i], entries[j] = entries[j], entries[i]
	}
	if !reflect.DeepEqual(forward, mustRecordingTree(t, entries)) {
		t.Fatal("path identity depends on insertion order")
	}
	found := map[string]bool{}
	var walk func([]RecordingPath)
	walk = func(nodes []RecordingPath) {
		for _, node := range nodes {
			found[node.FullPath] = true
			walk(node.Children)
		}
	}
	walk(forward[0].Paths)
	for _, path := range paths {
		if !found[path] {
			t.Error("lost path", path)
		}
	}
	if forward[0].RecordingCount != len(paths) {
		t.Fatal(forward)
	}
}

// Tests inspect only successfully bounded trees.
func mustRecordingTree(t *testing.T, entries []model.TreeEntry) []RecordingOrigin {
	t.Helper()
	tree, err := BuildRecordingTree(context.Background(), entries)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// A single deep path used to expand into a megabyte of repeated prefixes.
func TestRecordingTreeExpansionLimits(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		count      int
	}{
		{"deep import", strings.Repeat("/s", 1000), 1},
		{"depth overflow", strings.Repeat("/s", 65), 1},
		{"large segment", "/" + strings.Repeat("x", MaxOutputBytes), 1},
		{"broad tree", "/", 1000},
		{"escaped output", "/" + strings.Repeat("\x00", 8000), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entries := make([]model.TreeEntry, tc.count)
			for i := range entries {
				entries[i] = model.TreeEntry{Scheme: "https", Host: "example.test", Port: 443, Path: tc.path + strconv.Itoa(i), Count: 1}
			}
			tree, err := BuildRecordingTree(context.Background(), entries)
			if PublicError(err).Code != "TREE_TOO_LARGE" || tree != nil {
				t.Fatalf("tree=%v error=%v", tree, err)
			}
		})
	}
	entries := []model.TreeEntry{{Scheme: "https", Host: "example.test", Port: 443, Path: strings.Repeat("/s", 64), Count: 1}}
	tree := mustRecordingTree(t, entries)
	for _, view := range []any{tree, endpointOrigins(tree)} {
		data, err := json.Marshal(view)
		if err != nil || len(data) > MaxOutputBytes/2 {
			t.Fatalf("bounded depth produced %d bytes: %v", len(data), err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if tree, err := BuildRecordingTree(ctx, entries); !errors.Is(err, context.Canceled) || tree != nil {
		t.Fatal(tree, err)
	}
}

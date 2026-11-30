package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

func TestRecordingTreeRootIPv6AndTransportParity(t *testing.T) {
	entries := []model.TreeEntry{
		{Scheme: "http", Host: "::1", Port: 80, Path: "/", Count: 2},
		{Scheme: "http", Host: "::1", Port: 80, Path: "/api/users", Count: 3},
		{Scheme: "http", Host: "::1", Port: 80, Path: "/api", Count: 4},
	}
	var shared *operations.Service
	srv := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Recordings = &mockRecordingStore{getTreeFn: func(context.Context) ([]model.TreeEntry, error) { return entries, nil }}
		shared = operations.NewEphemeral(operations.Config{Recordings: cfg.Recordings})
		cfg.Operations = shared
		t.Cleanup(func() { _ = shared.Close(context.Background()) })
	})
	defer func() { _ = srv.Shutdown(context.Background()) }()
	w := httptest.NewRecorder()
	srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/recordings/tree", nil))
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var tree []operations.RecordingOrigin
	if err := json.Unmarshal(w.Body.Bytes(), &tree); err != nil {
		t.Fatal(err)
	}
	if len(tree) != 1 || tree[0].Origin != "http://[::1]:80" || tree[0].Scheme != "http" || tree[0].Host != "::1" || tree[0].Port != 80 || tree[0].RecordingCount != 9 {
		t.Fatal(tree)
	}
	if len(tree[0].Paths) != 2 || tree[0].Paths[0].FullPath != "/" || tree[0].Paths[0].RecordingCount != 2 || tree[0].Paths[1].RecordingCount != 7 {
		t.Fatal(tree[0].Paths)
	}
	var wire []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &wire); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"origin", "scheme", "host", "port", "recording_count", "paths"} {
		if _, ok := wire[0][key]; !ok {
			t.Fatalf("REST field %s lost", key)
		}
	}
	if len(wire[0]) != 6 {
		t.Fatal("MCP fields leaked into REST response", wire)
	}
	page, err := shared.Tree(context.Background(), 50, 0)
	if err != nil || page.Partial || page.CountsScope != "page" || page.NextOffset != nil || !reflect.DeepEqual(page.Entries, entries) {
		t.Fatal(page, err)
	}
	if len(page.Origins) != 1 || page.Origins[0].Origin != tree[0].Origin || page.Origins[0].Recordings != tree[0].RecordingCount {
		t.Fatal(page)
	}
	assertTreePathsAgree(t, tree[0].Paths, page.Origins[0].Paths)
	// A limited page counts only its selected entries, including a root-only page.
	page, err = shared.Tree(context.Background(), 1, 0)
	if err != nil || !page.Partial || page.NextOffset == nil || *page.NextOffset != 1 || len(page.Origins) != 1 || page.Origins[0].Recordings != 2 || page.Origins[0].Paths[0].Path != "/" {
		t.Fatal(page, err)
	}
}
func assertTreePathsAgree(t *testing.T, rest []operations.RecordingPath, mcp []*operations.EndpointNode) {
	t.Helper()
	if len(rest) != len(mcp) {
		t.Fatal("transport paths differ", rest, mcp)
	}
	for i, path := range rest {
		other := mcp[i]
		if path.Segment != other.Segment || path.FullPath != other.Path || path.RecordingCount != other.Recordings {
			t.Fatal(path, other)
		}
		assertTreePathsAgree(t, path.Children, other.Children)
	}
}
func TestRecordingTreeEmptyResponseIsArray(t *testing.T) {
	srv := newTestServer(t)
	defer func() { _ = srv.Shutdown(context.Background()) }()
	w := httptest.NewRecorder()
	srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/recordings/tree", nil))
	if w.Code != 200 || w.Body.String() != "[]" {
		t.Fatal(w.Code, w.Body.String())
	}
}

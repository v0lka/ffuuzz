package operations

import (
	"context"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

type pagedTreeStore struct {
	RecordingStore
	calls         int
	limit, offset int
}

func (s *pagedTreeStore) GetTreePage(_ context.Context, limit, offset int) ([]model.TreeEntry, error) {
	s.calls++
	s.limit, s.offset = limit, offset
	return []model.TreeEntry{{Scheme: "http", Host: "example.test", Port: 80, Path: "/a", Count: 2}, {Scheme: "http", Host: "example.test", Port: 80, Path: "/b", Count: 3}, {Scheme: "http", Host: "example.test", Port: 80, Path: "/c", Count: 5}}, nil
}

// Paging must reach storage; a truncated full-tree fallback would defeat the bound.
func TestRecordingTreePageUsesBoundedStorageAndPageCounts(t *testing.T) {
	store := &pagedTreeStore{}
	service := NewEphemeral(Config{Recordings: store})
	defer func() { _ = service.Close(context.Background()) }()
	page, err := service.RecordingTreePage(context.Background(), 2, 4)
	if err != nil {
		t.Fatal(err)
	}
	if store.calls != 1 || store.limit != 3 || store.offset != 4 || page.NextOffset == nil || *page.NextOffset != 6 || page.CountsScope != "page" || len(page.Items) != 1 || page.Items[0].RecordingCount != 5 {
		t.Fatal(store, page)
	}
	withoutBound := NewEphemeral(Config{Recordings: &struct{ RecordingStore }{}})
	defer func() { _ = withoutBound.Close(context.Background()) }()
	if _, err := withoutBound.Tree(context.Background(), 2, 0); PublicError(err).Code != "UNAVAILABLE" {
		t.Fatal(err)
	}
}

type treeRowsStore struct {
	RecordingStore
	rows []model.TreeEntry
}

func (s treeRowsStore) GetTree(context.Context) ([]model.TreeEntry, error) { return s.rows, nil }
func (s treeRowsStore) GetTreePage(context.Context, int, int) ([]model.TreeEntry, error) {
	return s.rows, nil
}

// All entry points reject expansion rather than returning a truncated or partial tree.
func TestRecordingTreeLimitsApplyToEveryProjection(t *testing.T) {
	service := NewEphemeral(Config{Recordings: treeRowsStore{rows: []model.TreeEntry{{Scheme: "https", Host: "example.test", Port: 443, Path: strings.Repeat("/s", 1000), Count: 1}}}})
	defer func() { _ = service.Close(context.Background()) }()
	if tree, err := service.RecordingTree(context.Background()); PublicError(err).Code != "TREE_TOO_LARGE" || tree != nil {
		t.Fatal(tree, err)
	}
	if page, err := service.RecordingTreePage(context.Background(), 50, 0); PublicError(err).Code != "TREE_TOO_LARGE" || len(page.Items) != 0 {
		t.Fatal(page, err)
	}
	if page, err := service.Tree(context.Background(), 50, 0); PublicError(err).Code != "TREE_TOO_LARGE" || len(page.Origins) != 0 {
		t.Fatal(page, err)
	}
}

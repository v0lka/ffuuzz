package endpoint

import "testing"

func TestStatisticalPathsPreserveEmptySegments(t *testing.T) {
	for _, prefix := range []string{"/api/widgets/", "/api//widgets/"} {
		root := newTrieNode()
		for _, value := range []string{"blue", "red", "green", ""} {
			root.observe(SplitPathSegments(prefix + value + "/"))
		}
		root.collapse(SplitPathSegments(prefix[:len(prefix)-1]))
		for _, path := range []string{prefix + "yellow/", prefix + "blue/"} {
			if got := root.capturePath(SplitPathSegments(path), path); got != prefix+Placeholder+"/" {
				t.Fatalf("path %q became %q", path, got)
			}
		}
		empty := prefix + "/"
		if got := root.capturePath(SplitPathSegments(empty), empty); got != empty {
			t.Fatalf("slash structure became a parameter: %q", got)
		}
	}
}

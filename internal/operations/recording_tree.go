package operations

import (
	"context"
	"sort"
	"strings"

	"ffuuzz/internal/model"
)

// RecordingPath counts recordings at this path and in all of its descendants.
type RecordingPath struct {
	Segment        string          `json:"segment"`
	FullPath       string          `json:"full_path"`
	RecordingCount int             `json:"recording_count"`
	Children       []RecordingPath `json:"children"`
}
type RecordingOrigin struct {
	Origin         string          `json:"origin"`
	Scheme         string          `json:"scheme"`
	Host           string          `json:"host"`
	Port           int             `json:"port"`
	RecordingCount int             `json:"recording_count"`
	Paths          []RecordingPath `json:"paths"`
}

type recordingOriginKey struct {
	scheme, host string
	port         int
}
type recordingBranch struct {
	path     string
	count    int
	children map[string]*recordingBranch
}

// BuildRecordingTree groups the supplied entries only. Both complete REST trees
// and paginated MCP trees use the same path, origin and subtree-count rules.
func BuildRecordingTree(ctx context.Context, entries []model.TreeEntry) ([]RecordingOrigin, error) {
	// Bound expansion before allocating nodes or constructing repeated full paths.
	const maxDepth = 64
	budget := MaxOutputBytes / 2
	tooLarge := func() error {
		return Fail("TREE_TOO_LARGE", "recording tree exceeds preview limits; use a smaller page or recording export", KindTooLarge)
	}
	if len(entries) > 1000 {
		return nil, tooLarge()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	roots := make(map[recordingOriginKey]*recordingBranch)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Six bytes cover the worst JSON escaping of each source byte. Include the
		// flat MCP entries as well as the nested projection in the same budget.
		entryBytes := len(entry.Path) + len(entry.Scheme) + len(entry.Host)
		if entryBytes > budget/6 {
			return nil, tooLarge()
		}
		budget -= 6*entryBytes + 160
		if budget < 0 {
			return nil, tooLarge()
		}
		path := entry.Path
		if path == "" {
			path = "/"
		}
		trimmed := strings.TrimPrefix(path, "/")
		if strings.Count(trimmed, "/")+1 > maxDepth {
			return nil, tooLarge()
		}
		key := recordingOriginKey{entry.Scheme, entry.Host, entry.Port}
		if roots[key] == nil {
			budget -= 128 + 6*(2*len(entry.Scheme)+2*len(entry.Host)+32)
			if budget < 0 {
				return nil, tooLarge()
			}
			roots[key] = &recordingBranch{}
		}
		node := roots[key]
		// Empty segments carry routing meaning, including trailing and repeated slashes.
		pathBytes := 0
		for segment := range strings.SplitSeq(trimmed, "/") {
			pathBytes += 1 + len(segment)
			child := node.children[segment]
			if child == nil {
				budget -= 160 + 6*(len(segment)+pathBytes)
				if budget < 0 {
					return nil, tooLarge()
				}
				if node.children == nil {
					node.children = make(map[string]*recordingBranch)
				}
				child = &recordingBranch{}
				node.children[segment] = child
			}
			node = child
		}
		node.count += entry.Count
		node.path = path
	}
	keys := make([]recordingOriginKey, 0, len(roots))
	for key := range roots {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.scheme != b.scheme {
			return a.scheme < b.scheme
		}
		if a.host != b.host {
			return a.host < b.host
		}
		return a.port < b.port
	})
	result := make([]RecordingOrigin, 0, len(keys))
	for _, key := range keys {
		paths, total := roots[key].paths("")
		result = append(result, RecordingOrigin{
			Origin: (model.TargetInfo{Scheme: key.scheme, Host: key.host, Port: key.port}).Origin(),
			Scheme: key.scheme, Host: key.host, Port: key.port, RecordingCount: total, Paths: paths,
		})
	}
	return result, nil
}

func (n *recordingBranch) paths(parent string) ([]RecordingPath, int) {
	keys := make([]string, 0, len(n.children))
	for segment := range n.children {
		keys = append(keys, segment)
	}
	sort.Strings(keys)
	var result []RecordingPath
	total := n.count
	for _, segment := range keys {
		child := n.children[segment]
		path := child.path
		if path == "" {
			path = parent + "/" + segment
		}
		children, count := child.paths(path)
		result = append(result, RecordingPath{Segment: segment, FullPath: path, RecordingCount: count, Children: children})
		total += count
	}
	return result, total
}

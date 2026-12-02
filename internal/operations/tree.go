package operations

import "sort"

type EndpointNode struct {
	Segment    string          `json:"segment"`
	Path       string          `json:"path"`
	Recordings int             `json:"recordings"`
	Children   []*EndpointNode `json:"children"`
}
type EndpointOrigin struct {
	Origin     string          `json:"origin"`
	Recordings int             `json:"recordings"`
	Paths      []*EndpointNode `json:"paths"`
}

// MCP keeps its existing field names, non-nil lists and origin ordering.
func endpointOrigins(tree []RecordingOrigin) []EndpointOrigin {
	result := make([]EndpointOrigin, 0, len(tree))
	for _, origin := range tree {
		result = append(result, EndpointOrigin{Origin: origin.Origin, Recordings: origin.RecordingCount, Paths: endpointNodes(origin.Paths)})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Origin < result[j].Origin })
	return result
}
func endpointNodes(paths []RecordingPath) []*EndpointNode {
	result := make([]*EndpointNode, 0, len(paths))
	for _, path := range paths {
		result = append(result, &EndpointNode{Segment: path.Segment, Path: path.FullPath, Recordings: path.RecordingCount, Children: endpointNodes(path.Children)})
	}
	return result
}

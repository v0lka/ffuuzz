package endpoint

import (
	"cmp"
	"context"
	"fmt"
)

func (r *Resolver) readCatalogue(ctx context.Context) (map[Origin]*trieNode, []Origin, int, error) {
	tries := make(map[Origin]*trieNode)
	var origins []Origin
	var after *CataloguePath
	rows, bytes, nodes := 0, 0, 0
	partial := func(reason string) (map[Origin]*trieNode, []Origin, int, error) {
		return tries, origins, nodes, &PartialCatalogueError{Reason: reason, Rows: rows, Bytes: bytes, Origins: len(origins), Nodes: nodes}
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, 0, err
		}
		limit := min(CataloguePageSize, maxCatalogueRows-rows)
		page, err := r.merger.ReadCataloguePage(ctx, after, limit)
		if err != nil {
			return nil, nil, 0, fmt.Errorf("read endpoint catalogue: %w", err)
		}
		if len(page.Paths) > limit || (len(page.Paths) == 0 && page.More) {
			return nil, nil, 0, fmt.Errorf("invalid endpoint catalogue page")
		}
		for _, path := range page.Paths {
			if err := ctx.Err(); err != nil {
				return nil, nil, 0, err
			}
			if path.Oversized || len(path.Path) > CataloguePathBytes || len(path.Origin.Host) > CatalogueHostBytes || len(path.Origin.Scheme) > CatalogueSchemeBytes {
				return partial("row size")
			}
			if after != nil && compareCatalogue(path, *after) <= 0 {
				return nil, nil, 0, fmt.Errorf("endpoint catalogue cursor did not advance")
			}
			segments := SplitPathSegments(path.Path)
			if len(segments) > maxResolverSegments {
				return partial("path segments")
			}
			cost := len(path.Path) + len(path.Origin.Scheme) + len(path.Origin.Host)
			if cost > maxCatalogueBytes-bytes {
				return partial("bytes")
			}
			root := tries[path.Origin]
			if root == nil {
				if len(tries) >= maxResolverOrigins {
					return partial("origins")
				}
				if len(segments)+1 > maxResolverNodes-nodes {
					return partial("nodes")
				}
				root = newTrieNode()
				tries[path.Origin] = root
				origins = append(origins, path.Origin)
				nodes++
			} else if root.missingNodes(segments) > maxResolverNodes-nodes {
				return partial("nodes")
			}
			if len(segments) > 0 {
				nodes += root.observe(segments)
			}
			rows++
			bytes += cost
			cursor := path
			after = &cursor
		}
		if !page.More {
			return tries, origins, nodes, nil
		}
		if rows == maxCatalogueRows {
			return partial("rows")
		}
	}
}

// Match PostgreSQL's C collation, including non-ASCII bytes.
func compareCatalogue(a, b CataloguePath) int {
	return cmp.Or(cmp.Compare(a.Origin.Scheme, b.Origin.Scheme), cmp.Compare(a.Origin.Host, b.Origin.Host),
		cmp.Compare(a.Origin.Port, b.Origin.Port), cmp.Compare(a.Path, b.Path))
}

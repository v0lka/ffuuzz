package endpoint

import "context"

const CataloguePageSize = 128
const CataloguePathBytes = 8192
const CatalogueHostBytes = 255
const CatalogueSchemeBytes = 8

const maxCatalogueRows = 65536
const maxCatalogueBytes = 32 << 20

// CataloguePath is one distinct stored origin/path, with oversized fields omitted.
type CataloguePath struct {
	Origin    Origin
	Path      string
	Oversized bool
}

type CataloguePage struct {
	Paths []CataloguePath
	More  bool
}

// CatalogueReader returns byte-bounded pages in C-collated origin/path order.
// After is exclusive; callers must finish reading before rewriting paths.
// Each call releases its rows and connection before returning.
type CatalogueReader interface {
	ReadCataloguePage(ctx context.Context, after *CataloguePath, limit int) (CataloguePage, error)
}

// PartialCatalogueError reports an optional index stopped at a safety budget.
type PartialCatalogueError struct {
	Reason  string
	Rows    int
	Bytes   int
	Origins int
	Nodes   int
}

func (e *PartialCatalogueError) Error() string { return "partial endpoint catalogue: " + e.Reason }

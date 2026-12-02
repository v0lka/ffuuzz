package db

import (
	"context"
	"fmt"

	"ffuuzz/internal/endpoint"
)

const cataloguePageSQL = `WITH page AS (
 SELECT DISTINCT target_scheme COLLATE "C" AS scheme,
 target_host COLLATE "C" AS host, target_port AS port,
 target_path COLLATE "C" AS path
 FROM recordings
 WHERE (NOT $1::boolean OR
 (target_scheme COLLATE "C", target_host COLLATE "C", target_port, target_path COLLATE "C") >
 ($2::text COLLATE "C", $3::text COLLATE "C", $4::integer, $5::text COLLATE "C"))
 ORDER BY scheme, host, port, path
 LIMIT $6
)
SELECT CASE WHEN octet_length(p.scheme) <= $7 THEN p.scheme ELSE '' END,
 CASE WHEN octet_length(p.host) <= $8 THEN p.host ELSE '' END, p.port,
 CASE WHEN octet_length(p.path) <= $9 THEN p.path ELSE '' END,
 (octet_length(p.scheme) > $7 OR octet_length(p.host) > $8 OR octet_length(p.path) > $9)
 FROM page p ORDER BY p.scheme, p.host, p.port, p.path`

// ReadCataloguePage never transfers oversized keys or retains a database cursor.
func (s *RecordingStore) ReadCataloguePage(ctx context.Context, after *endpoint.CataloguePath, limit int) (_ endpoint.CataloguePage, storageErr error) {
	defer normalizeStorageError(&storageErr)
	if err := ctx.Err(); err != nil {
		return endpoint.CataloguePage{}, err
	}
	if limit < 1 || limit > endpoint.CataloguePageSize {
		return endpoint.CataloguePage{}, fmt.Errorf("invalid catalogue page limit")
	}
	var cursor endpoint.CataloguePath
	if after != nil {
		cursor = *after
	}
	if cursor.Oversized || len(cursor.Path) > endpoint.CataloguePathBytes || len(cursor.Origin.Host) > endpoint.CatalogueHostBytes || len(cursor.Origin.Scheme) > endpoint.CatalogueSchemeBytes {
		return endpoint.CataloguePage{}, fmt.Errorf("invalid catalogue cursor")
	}
	rows, err := s.db.QueryxContext(ctx, cataloguePageSQL, after != nil,
		cursor.Origin.Scheme, cursor.Origin.Host, cursor.Origin.Port, cursor.Path, limit+1,
		endpoint.CatalogueSchemeBytes, endpoint.CatalogueHostBytes, endpoint.CataloguePathBytes)
	if err != nil {
		return endpoint.CataloguePage{}, fmt.Errorf("read catalogue page: %w", err)
	}
	defer func() { _ = rows.Close() }()
	page := endpoint.CataloguePage{Paths: make([]endpoint.CataloguePath, 0, limit)}
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return endpoint.CataloguePage{}, err
		}
		if len(page.Paths) == limit {
			page.More = true
			break
		}
		var path endpoint.CataloguePath
		if err := rows.Scan(&path.Origin.Scheme, &path.Origin.Host, &path.Origin.Port, &path.Path, &path.Oversized); err != nil {
			return endpoint.CataloguePage{}, fmt.Errorf("scan catalogue path: %w", err)
		}
		page.Paths = append(page.Paths, path)
	}
	if err := rows.Err(); err != nil {
		return endpoint.CataloguePage{}, fmt.Errorf("read catalogue rows: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return endpoint.CataloguePage{}, err
	}
	if err := rows.Close(); err != nil {
		return endpoint.CataloguePage{}, fmt.Errorf("close catalogue page: %w", err)
	}
	return page, nil
}

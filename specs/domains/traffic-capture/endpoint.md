# Endpoint Resolution

## Responsibility

Normalizes HTTP paths (replacing dynamic segments like UUIDs and numeric IDs with `{_}`) and detects parameterized endpoint patterns via statistical trie analysis. When enough recordings share a parameterized path segment, the resolver triggers a database merge that collapses those recordings into a single endpoint group.

## Key Types

```go
// Origin identifies a target by scheme, host, and port.
type Origin struct {
    Scheme string
    Host   string
    Port   int
}

// Merger is the interface that the DB layer implements for recording merge
// operations triggered by endpoint pattern collapses.
type Merger interface {
    CatalogueReader
    MergeRecordings(ctx context.Context, origin Origin,
        sourcePrefixes []string, targetPrefix string) (int, error)
}

type CatalogueReader interface {
    ReadCataloguePage(ctx context.Context, after *CataloguePath, limit int) (CataloguePage, error)
}
```

## Public API

### `NewResolver(merger Merger, logger zerolog.Logger) *Resolver`
Creates an empty resolver. Call `RebuildFromDB` to populate the trie from existing recordings.

### `RebuildFromDB(ctx context.Context) error`
Reads ordered catalogue pages within a bounded budget at startup. A complete rebuild can merge detected collapses synchronously. A partial rebuild keeps the sampled trie and skips startup merges. A read error leaves the previous trie in place.

### `ObservePath(origin Origin, normalizedPath string) string`
Records an already-normalised path for the given origin. Updates the trie. If the observation triggers a statistical collapse (a segment has exceeded the cardinality threshold), fires an async `MergeRecordings` call and returns the collapsed path. Otherwise returns the input path unchanged.

### `RecordPath(ctx context.Context, origin Origin, path string, persist func(string) error) error`
The recorder uses this method to apply known path patterns, persist the capture, and submit catalogue reconciliation after the write succeeds.

### `NormalizePath(path string) string`
Standalone heuristic function. Recognized UUIDs, numeric IDs, long hexadecimal strings, hashed filenames and high-entropy tokens use the common `{_}` placeholder. The recorder normalizes its catalogue path before calling `RecordPath`.

### `SplitPathSegments(path string) []string`
Returns path segments while preserving empty segments and trailing slashes. Slash structure never collapses into a parameter; `/` returns no segments.

## Two-Phase Normalization

### Phase 1: Heuristic (Regex-based)
`NormalizePath()` uses regex patterns to identify well-known parameter types. This is cheap, synchronous, and catches obvious cases without statistical analysis.

### Phase 2: Statistical (Trie-based)
The resolver maintains a segment trie per origin. A collapse needs at least three literal children and a ratio of literal children to observations greater than 0.3. If a `{_}` sibling already exists, two literal children suffice. Database reconciliation preserves recordings referenced by campaigns or findings.

## Trie Structure

```
Origin: https://api.example.com:443

Trie:
  /
  └── api/
      └── v1/
          ├── users/     ← child IDs can collapse to {_}
          │   └── ...
          ├── orders/    ← collapsed to {_}
          │   └── ...
          └── health     ← leaf, low cardinality, stays as "health"
```

Each `trieNode` tracks:
- `children`: map of child segments → child nodes
- `observationCount`: the distinct recording paths observed through the node
- `collapsed`: whether this node has been collapsed to `{_}`

## Collapse Detection

After a capture is acknowledged, the resolver observes its path in the trie and checks the affected positions for collapse. A collapse queues a catalogue rewrite for its source prefixes. Bounded worker shards preserve merge order for each origin. The resolver retries the same rewrite until storage acknowledges it or the resolver shuts down.

## Invariants

- The recorder calls `NormalizePath()` before `RecordPath()`.
- Path normalisation is idempotent. Calling `NormalizePath` twice produces the same result.
- The trie is per-origin. A path like `/api/users/123` on `https://api.example.com:443` is tracked independently from the same path on `https://api.example.com:8443`.
- `ObservePath` accepts only normalized paths as input. Passing a raw path may prevent proper collapse detection.
- Merge operations are asynchronous. The recording is already persisted before the merge fires. A failed merge does not affect the recording.
- `RebuildFromDB` errors are non-fatal. Later captures can populate the trie incrementally.
- The resolver's state mutex protects trie operations. Writer barriers coordinate catalogue rebuild, merges and capture writes.

## Dependencies

| Package | Used for |
|---------|----------|
| `internal/metrics` | `EndpointCollapses` counter, `EndpointMerges` counter |

## Edge Cases

- **Root path (`/`)**: `NormalizePath` returns `"/"`; `SplitPathSegments` returns no segments.
- **Empty path**: Returns `""`.
- **Path with trailing slash**: Preserved in normalization. `/users/123/` → `/users/{_}/`.
- **All segments already collapsed**: `ObservePath` returns the path unchanged.
- **Merge times out**: Each merge attempt has a 60-second deadline. The resolver retries with backoff without waiting for another capture.

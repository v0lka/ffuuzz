# Recordings

## Overview

Recordings provide HTTP inputs for fuzzing campaigns. The MITM proxy groups independent exchanges by origin and normalized endpoint. Browser capture, crawling and imports also produce recordings. A recording can contain independent examples or an ordered scenario. The API provides import, export, browsing, and deletion.

## Key Files

| File | Role |
|------|------|
| `internal/model/recording.go` | `RecordingSession`, `Exchange`, `RequestData`, `ResponseData`, `TreeEntry` |
| `internal/recorder/recorder.go` | `Recorder` interface, `TxRecord`, `DBRecorder` |
| `internal/db/recordings.go` | `RecordingStore` construction and SQL row conversion |
| `internal/db/recordings_read.go` | Recording lookup, lists and endpoint tree reads |
| `internal/db/recordings_write.go` | Recording writes, appends and deletion |
| `internal/db/recordings_export.go` | Incremental recording export query and iteration |
| `internal/db/recordings_merge.go` | Transactional recording merge and target-path rewriting |
| `internal/api/recordings.go` | HTTP adaptation and private export spooling |
| `internal/operations/recordings.go` | Recording catalogue queries and deletion rules |
| `internal/operations/recording_export.go` | Incremental recording JSON encoding |
| `internal/operations/curl.go` | Complete local request selection and cURL export |
| `internal/operations/artifact_read.go` | Shared optional/required artifact lookup and original-byte reads |
| `internal/operations/recording_tree.go` | Shared recording tree rules |
| `internal/operations/recording_filter.go` | Shared origin validation and literal prefix preparation |
| `internal/operations/recording_read.go` | Shared recording lookup and entry/body projection |
| `internal/operations/tree.go` | MCP tree response adaptation |

Crawler implementation remains in one package: `service.go` owns job admission
and public lifecycle methods; `run.go` holds execution and progress;
`request_policy.go` holds scope and credential checks; `recordings.go` holds
bounded recording writes; `redact.go` holds private-error and URL redaction.
These files share the existing service/run state and cancellation ownership.

OpenAPI import keeps document parsing in `internal/openapi/openapi.go`, seed
assembly in `seeds.go`, HTTP exchange construction in `request.go`, bounded
schema values in `schema_values.go`, schema hints in `schema_hints.go`, and
base-URL resolution in `urls.go`. Recursion and value budgets belong to the
same bounded schema traversal throughout these helpers.

## Core Types

Selected fields from `internal/model/recording.go`.

```go
type RecordingSession struct {
    SchemaVersion int
    ID            string
    Kind          RecordingKind
    Source        string
    CreatedAt     time.Time
    Target        TargetInfo
    Entries       []Exchange
    EntryCount    int
}

type TargetInfo struct {
    Scheme string
    Host   string
    Port   int
    Path   string
}

type Exchange struct {
    RequestID  string
    StartedAt  time.Time
    DurationMs int64
    Request    RequestData
    Response   ResponseData
}

type TreeEntry struct {
    Scheme string
    Host   string
    Port   int
    Path   string
    Count  int
}
```

## API Endpoints

| Method | Path | Description |
|--------|------|-------------|
| POST | `/api/v1/recordings/import` | Import recordings from a JSON `{"sessions":[...]}` envelope |
| GET | `/api/v1/recordings/tree` | Get aggregated recording tree grouped by origin+path |
| GET | `/api/v1/recordings/export` | Export complete recordings filtered by host and prefix in a `{"sessions":[...]}` envelope |
| GET | `/api/v1/recordings` | List recording sessions (no entries, metadata only). Supports `host` and `path_prefix` filters. Paginated (limit default 50, offset 0). |
| GET | `/api/v1/recordings/:id` | Read recording metadata. `include_entries=true` requests a bounded legacy preview. |
| GET | `/api/v1/recordings/:id/entries` | Browse exchanges with pagination and a `max_body_bytes` preview limit. |
| DELETE | `/api/v1/recordings/:id` | Delete a recording. Returns 409 if referenced by a campaign or finding. |
| DELETE | `/api/v1/recordings/by-prefix` | Delete recordings matching origin (scheme, host, port) and path prefix. |

## Data Flow

[Proxy recording](traffic-capture/recorder.md) stores independent exchanges
under appendable catalogue entries. The [Proxy–Recorder contract](../contracts/proxy-recorder.md#data-flow)
describes the write path. Import and export operate on explicit recordings
through the API and retain each recording's identity.

## Import and Export Boundaries

- JSON imports accept one `{"sessions":[...]}` document up to 10 MiB. All REST formats and MCP use the same operation to validate a maximum of 10,000 sessions and reject duplicate IDs before writes.
- `ImportPrepared` also validates its selection, so callers cannot bypass these checks by submitting already parsed sessions.
- REST keeps its HTTP 201 partial-result contract with imported/skipped/failed counts and errors; the shared operation also returns `PARTIAL_IMPORT` to callers that handle application errors. Invalid selections return 413 `IMPORT_LIMIT` or 409 `DUPLICATE_ID` with no writes.
- Export keeps full exchange bodies and schema hints. The store streams one exchange per callback from a single ordered SELECT; the application writer emits JSON incrementally, while REST spools it into a private temporary file and removes the file after the response. No entire corpus or session is retained in memory.
- Export with no matches returns `{"sessions":[]}`. Database failures before download produce an error response.

## HTTP Workspace

- The header keeps two groups visible: traffic collection (test browser, crawling, import, main proxy) and checks (Autopilot, manual campaigns). Saved recordings have a separate library link. Native gRPC navigation and protocol switching retain their existing routes.
- `/ui/recordings` is the library. `capture=browser`, `capture=import` and `capture=proxy` select collection workspaces; `/ui/crawl` retains crawl job links. A `browser_session` link opens browser controls unless an explicit collection workspace is selected. Navigation preserves resource IDs, query parameters and fragments without redirecting canonical routes.
- Browser and import forms retain their in-memory drafts while switching collection workspaces on the recordings route. Hidden browser controls retain command ownership but do not discover a session and navigate away from the selected workspace. Unknown owned browser commands remain accessible from the library. Opening a workspace never starts a browser, crawler, campaign or Autopilot task.
- Source forms use borderless label/control rows, stacked on narrow screens. Inline and dialog imports share file detection, validation, upload ownership and partial-result handling. Choosing a file does not submit it; duplicate submission and changing the file remain blocked during upload.
- Each collection workspace links back to the library. The library explains Autopilot's input/scope/plan approval flow and the manual campaign wizard; choosing a method does not automatically start a check.
- Process counters remain adjacent to status and timing and use acknowledged data. WorkProgress uses server timestamps and freezes elapsed time at the saved bound when observation is stale. Import elapsed time describes the pending upload request. Budgets are not progress totals; Autopilot usage covers the whole task, and campaign totals remain distinct from latest-run timing.
- Proxy capture warnings remain visible in the library regardless of catalogue filters or an empty list. The dedicated proxy workspace shows all process-wide counters, separately from browser, crawl and import results.

## Recording Tree

REST and MCP share `operations.BuildRecordingTree` for origin grouping, path construction and subtree counts. REST keeps `origin/scheme/host/port/recording_count/paths` and `segment/full_path/recording_count/children` fields; MCP adapts these to its existing `recordings/path` field names.

- Origins use `net.JoinHostPort`, so IPv6 is bracketed, e.g. `http://[::1]:80`, while the separate host field remains `::1`.
- A root endpoint is an explicit path node with an empty segment and `full_path: "/"`; the UI labels it `/`. Its count includes only root recordings, while the origin count includes every path.
- Other path nodes count their own recordings plus descendants. Duplicate rows add counts; paths and origins are ordered deterministically.
- Recorded terminal paths retain escaped separators, Unicode and trailing/repeated slashes. Intermediate nodes follow path segments.
- MCP and paginated REST counts describe only the selected page; pagination metadata is unchanged. The legacy REST route returns the complete tree within preview limits; an empty tree is `[]`.
- The shared builder accepts a request context and checks cancellation, at most 1,000 input rows, at most 64 path segments, and a conservative 128 KiB expansion budget before allocating nodes and repeated full paths. The budget includes JSON escaping, per-node overhead and flat MCP entries, so it also bounds node count. Exceeding a limit returns `TREE_TOO_LARGE` without a partial tree; callers can request a smaller page or export recordings. Stored paths are unchanged.
- Each request builds the shared tree once and adapts only the requested transport projection.

## Captured Body Display

`web/src/utils/body.ts` owns base64-byte and UTF-8 decoding for BodyViewer, finding comparisons and byte-preserving downloads. Complete text captures require valid UTF-8 and exclude binary control characters. Known truncated captures may end within a UTF-8 character; the readable prefix is retained with a replacement character and a truncation warning. Finding comparisons keep their existing 65,536-character encoded preview limit and source/state metadata. BodyViewer preserves JSON formatting, empty-body labels and binary fallbacks.

## Invariants

- Appendable proxy recordings group independent exchanges by origin and normalized path. Imported scenarios and manually captured independent inputs retain their own identities.
- Deleting a recording referenced by any campaign or finding returns HTTP 409 `IN_USE`. Foreign keys protect the reference during the DELETE, including concurrent writes. A rejected prefix deletion leaves the entire selection and its exchanges unchanged.
- Import is idempotent by session ID: an existing ID is skipped, while a new ID is inserted. Endpoint-based append belongs to traffic recording, not JSON import.
- Export returns full sessions (with entries). List returns metadata only (no entries).
- The proxy's capture limit bounds what is stored. Recording detail and entry pages also apply their requested preview limit during reads.
- The recording tree query aggregates in SQL using `GROUP BY target_scheme, target_host, target_port, target_path`.

## Dependencies

| Package | Used for |
|---------|----------|
| `internal/model` | `RecordingSession`, `Exchange`, `TreeEntry` |
| `internal/db` | `RecordingStore` PostgreSQL implementation, tree query |
| `internal/api` | REST handlers |
| `internal/recorder` | `Recorder` interface, `DBRecorder` |
| `internal/endpoint` | `Resolver` for path normalization and trie |

## Edge Cases

- **Import duplicate**: Existing session IDs are skipped; repeated IDs within one request are rejected before writes.
- **Delete by prefix with no matches**: Returns deleted count 0, no error.
- **Listing returns empty**: Returns HTTP 204 No Content.
- **Recording linked to any campaign or finding**: Single and prefix deletion return 409 `IN_USE`. Removing the reference permits later deletion; finding history and campaign selections are never detached automatically.
- **Truncated bodies**: Both request and response bodies have `body_truncated` flags. Bodies longer than `MaxBodyBytes` are truncated with the flag set.
- **Empty tree**: Returns empty JSON array `[]`.

## Shared selection rules

`operations` owns HTTP scheme, host-length and port validation, and literal
path-prefix escaping for recording queries, prefix deletion and campaign
selection. Recording list/export/delete keep their 253-byte host and 2048-byte
prefix bounds. Campaign selection retains its existing prefix contract.
Percent, underscore and backslash are escaped exactly once before store calls;
stores append their own wildcard with an explicit SQL escape character.
Each HTTP route retains its existing validation order, required parameters and
non-numeric port error. IPv6 hosts remain unbracketed filter values.

REST detail uses `RecordingDetail`. Recording cURL reads metadata through it,
then selects exchanges through `CURLExchanges`. MCP uses a separate bounded
storage projection and redacts its preview before returning it.

## Deletion and cURL ownership

Deletion checks and conflicts live in `operations`. HTTP returns 204 or the
deleted count. The corpus metric independently reads the retained count from storage.
Prefix input retains numeric port text until common validation, preserving the
distinction between malformed and out-of-range values.

Local recording/finding cURL routes use one application exchange selector and
`curlexport.Render`. Ambiguous request IDs are rejected, explicit selection
does not silently fall back, and multi-step sessions retain their limitation.
Bodies remain complete, IPv6 origins remain bracketed in exported URLs, and no
request is sent during export. Finding cURL keeps publication and identity checks
ahead of payload use. Local artifact downloads preserve original JSON bytes,
including legacy fields; model-facing previews keep their separate redaction.


## Legacy database upgrades

Migration 003 adds an empty `target_path` to preexisting sessions without
deleting, splitting or merging recordings, exchanges, campaign links or finding
references. An empty path means that the original session did not identify one
endpoint. Several such sessions may share an origin; a partial unique endpoint
index covers only nonempty paths. Captured concrete paths (including `/`)
retain uniqueness and normal endpoint append behavior. Migration 025 applies
the same index policy to databases already beyond migration 003.

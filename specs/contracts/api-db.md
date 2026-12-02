# API → DB

## Overview

Offline `storage -freeze-autopilot-task <UUID> [-apply]` previews or irreversibly
freezes one fully settled terminal task with an already published sealed report.
It requires an already applied, clean migration 049 or later; `OpenExisting`
maintenance never silently upgrades an older schema or reports a false release.
Migration 049 removes only unused document padding; actual history, create key,
receipts, report bytes and the independent Stop latch remain. The private marker
does not alter public task revision or historical events. Existing command retries
return their original receipt; fresh document-changing controls are rejected after
freezing. Stop can still be accepted without an additional journal entry, using
its existing `Accepted`/`Journaled` contract. No active/unknown work, cleanup,
permits, attempts or pending Fuzzer observations may remain. The runtime ownership
lock excludes running executors. Frozen history cannot be reopened; downgrade
049 refuses any frozen rows instead of silently restoring writes or reserves.

Offline `storage -release-failed-starts-before <RFC3339> [-apply]` previews or
releases at most 128 closed HTTP reservations per invocation. Only retained
`FAILED`/`INTERRUPTED` Start/repeat operations older than the cutoff (at least
24 hours old), with no actual campaign run, qualify. The runtime ownership lock
excludes running executors through commit. `remaining` reports further eligible
reservations for an explicit repeat of the command.

Migration 048 keeps each released row as the original closed Stop receipt,
linked by `retired_start_id` to its retained Start operation. It releases the
reservation quota, not physical disk space. Public Stop fields/IDs and Start
idempotency remain unchanged; retired receipts cannot reopen or back a late run.
Their count is bounded by retained Start journal rows, rather than a separate
unbounded archive. Deleting the parent also removes its retired receipt without
decrementing reservation capacity twice. Rollback refuses insufficient capacity
for the old accounting instead of raising its configured limit.

Autopilot's durable foundation is a separate application boundary; public API
routes consume Workspace. Its storage ports are `autopilot/contract.Store` and
`BudgetStore`;
`db.AutopilotStore` implements transactional CAS/receipts, immutable snapshots
and independent Stop through runtime data/control pools. Migration 045 adds
authoritative budget counters and prepaid permits independent of task command
receipts. Admission checks epoch/revision/approved policy/ownership before the
effect; settlement retains unknown usage and works after Stop/full quota. See
[Autopilot](../domains/autopilot.md#implemented-durable-foundation).
Part 8.2 adds the consumer-owned `AttemptStore` and migration 046. Attempt
history and task action/resource links commit atomically, with fixed reserved
terminal capacity and immutable owner/source/terminal records. Plain UUID
provenance survives finding/run/campaign deletion and supports partitioned
findings. Task reservations use a separate undispatched journal; legacy manual
enqueue shares the admission lock and rejects occupied task slots. No transport
route or manual response shape is added or changed by this boundary.

Run-finding readers share canonical UUID, page and run-membership admission.
Their SQL remains separate: live Fuzzer/Triage reads require an existing finding,
while Reporter retains occurrences even after its detail row is deleted. Review
history and training likewise share JSON decoding only; source SQL and filters
remain separate, with ordered non-null empty pages and no partial corrupt page.

REST commands use application capabilities from the shared `operations.Service`;
those services own their storage ports. API catalog, dashboard, timeline and
health reads retain explicit narrow query interfaces. `db` implements these
consumer-owned ports; placing every storage method in API is not a requirement.

## Interfaces

The following compatibility/query types are defined in `internal/api/server.go`;
handlers retain narrower capabilities where needed:

```go
// RecordingStore — recordings CRUD
type RecordingStore interface {
    operations.RecordingStore   // GetByID, GetByIDs, Upsert, GetTree
    operations.RecordingCatalog // List, WalkExport, Delete, DeleteByPrefix
}

// CampaignStore — campaign CRUD
type CampaignStore interface {
    operations.CampaignStore         // GetByID, Create
    operations.CampaignFilterCreator // CreateWithFilter
    operations.CampaignEditor        // Update, AddRecordingsByFilter
    List(ctx context.Context, statusFilter string, limit, offset int) ([]model.Campaign, error)
}

// FindingStore — finding queries
type FindingStore = operations.FindingStore // Queries, reproduction and analysis updates

// HealthChecker — database health
type HealthChecker interface {
    Ping(ctx context.Context) error
}
```

## Implementations

| Interface | Implementation | Package | Notes |
|-----------|---------------|---------|-------|
| `RecordingStore` | `db.RecordingStore` | `internal/db` | PostgreSQL, sqlx |
| `CampaignStore` | `db.CampaignStore` | `internal/db` | PostgreSQL, optimistic locking |
| `FindingStore` | `db.FindingStore` | `internal/db` | PostgreSQL |
| `operations.ArtifactStore` | `db.ArtifactStore` | `internal/db` | Application-owned artifact metadata port |
| `HealthChecker` | `db.Database` | `internal/db` | `sqlx.DB.Ping` |

## Initialization

`runtime_storage.go:openStorage` constructs the concrete stores after acquiring
runtime database ownership. `runtime_operations.go:prepareOperations` injects
command/read ports into the shared application service. Finally,
`runtime_transports.go:prepareTransports` supplies that service through
`api.ServerConfig.Operations`, configuration editing through `Settings`, and
explicit query/health capabilities. It does not pass `Artifacts`, `Engine` or
`LLMTriager` fields to API.

## Data flow

```text
REST command -> application validation/command -> consumer-owned storage port
                                              -> db implementation / transaction
REST query   -> application read capability or explicit API query projection
                                              -> bounded db read
health       -> HealthChecker.Ping             -> database connection
```

Artifact reads use application authorization, confinement and public projection;
API does not read artifact files through a removed `api.ArtifactStore` port.

## Pagination

Pagination defaults, bounds and invalid-input handling are route-specific. See the
[Control API contract](control-api.openapi.json) for each route.

Legacy REST routes using `Server.parsePagination` apply:

- `limit`: default 50, max 50
- `offset`: default 0, max 1,000,000

These routes retain defaulting and upper clamping; negative values return 400.
Native gRPC list and schema routes use a default limit of 20 and strict validation
instead of legacy clamping.

Empty legacy bare-list responses use HTTP 204 No Content. Campaign runs and
finding occurrences return HTTP 200 with `[]`; paged envelopes such as the
Autopilot report manifest return HTTP 200 with an empty collection and paging
metadata. Follow each route's generated wire contract.

The `List` and `ListAll` methods on the stores accept raw limit/offset values. Legacy REST parsing keeps the defaults and caps above. Application finding queries independently validate the shared bounds before accessing storage.

### Latest human-review selection

`operations.FilteredFindingStore.ListFiltered(ctx,
contract.FindingReadFilter, limit, offset)` is an additive read capability.
`db.FindingStore` implements it; existing `ListAll` callers retain their method
and use the same SQL reader. Expanded filters fail with `UNAVAILABLE` when the
configured store lacks the capability, rather than filtering an incomplete page
in memory. Ordinary legacy selectors keep working with existing store adapters.

`FindingReadFilter` carries validated campaign/type/status/since selectors and:

| Selector | Accepted values | Meaning |
| --- | --- | --- |
| `severity` | `CRITICAL`, `HIGH`, `MEDIUM`, `LOW`, `INFO` | Formal finding severity |
| `review_label` | `true_positive`, `false_positive`, `unknown`, `unreviewed` | Latest human label, or no saved review |
| `review_priority` | `0`, `1`, `2`, `3`, `unassigned` | Latest human priority; unassigned includes no review and a latest revision without priority |

The global list, campaign list and findings export pass the same query
parameters. Their predicates are applied to the complete saved set before
limit/offset. An indexed latest-revision lateral join selects each review once
within the list statement and projects only `revision`, `label` and optional
`priority` into `Finding.human_review`. The detail query uses the same latest
revision rule. Both readers reject malformed summaries instead of treating
corrupt history as an unreviewed finding. No per-finding review HTTP or SQL
round trip is added to a page, and review author, notes and features remain out
of this projection.

## Recording Export Cursor

`WalkExport` performs one joined SELECT, so metadata and exchanges come from one statement snapshot. Recordings are contiguous in `created_at DESC, id` order; exchanges follow `seq_order, id`. Each visit supplies metadata without entries and one exchange, or nil once for an empty recording. Cancellation, scan failures, row errors and callback errors stop iteration and close the cursor.

`operations.WriteRecordingsExport` encodes visits incrementally. REST supplies a private 0600 temporary file before publishing download headers. Memory is proportional to one exchange plus fixed buffering, rather than the entire selected corpus; temporary disk usage is proportional to the export. The file is removed on success, failure or client cancellation. Storage failure produces an error response instead of a successful partial JSON download.

## Bounded application pages

`partial` and `next_offset` have independent meanings. A findings/export page
sets `partial` when findings remain unread; it may omit `next_offset` when the
maximum offset prevents continuation. A tree page also sets `partial` for any
nonzero offset because its counts describe only that page. Clients must not
infer completeness from a missing cursor or invent a cursor beyond the limit.

## Breaking Change Checklist

- [ ] Is the new method declared by its actual application or query consumer?
- [ ] Is the new method implemented in `db`?
- [ ] Does the method signature match between the consumer port and DB implementation?
- [ ] Are storage errors mapped at the application/query boundary without exposing SQL details?
- [ ] Does the new method have appropriate context cancellation support?
- [ ] Are all methods idempotent where they should be?

## Related

- [`api-engine.md`](api-engine.md) — API → Engine boundary
- [`cli-infrastructure.md`](cli-infrastructure.md) — wiring at startup
- [`engine-stores.md`](engine-stores.md) — Engine → DB stores (separate interfaces)

## Atomic campaign edits

REST edit and add-recordings commands use the optional consumer-owned `operations.CampaignEditor` capability (`Update` and `AddRecordingsByFilter`). Both PostgreSQL methods begin a transaction, lock `storage_budget` before the campaign row (matching storage trigger lock order), and reread status with `FOR UPDATE`. Only `CampaignStatus.CanEdit()` states may change configuration or seed links. Unknown states fail closed. A missing campaign returns `model.ErrCampaignNotFound`; an active campaign returns `model.ErrCampaignNotEditable`. No fields or links change on rejection. Creation and later filter additions share the same matching SQL and deduplication.

`GET /campaigns/:id/config` includes `config_revision`, and the campaign view includes `recording_revision` for the selected IDs. The editor sends `expected_config_revision` with a changed `config` and `expected_recording_revision` with a changed `recording_ids`. PostgreSQL checks each supplied revision inside the locked transaction before any writes and returns HTTP 409 `CAMPAIGN_CONFIG_CHANGED` or `CAMPAIGN_RECORDINGS_CHANGED` on mismatch. Clients can omit the revisions. The write updates only supplied fields. For `recording_ids`, only removed and added links change. An explicit empty list removes every link, while omission preserves the selection.

## Shared campaign creation

`operations.CampaignFilterCreator` is the optional consumer-owned capability
`CreateWithFilter(context.Context, model.Campaign, string, string, int, string) (int, error)`.
The API embeds application store contracts rather than repeating their signatures.
Both explicit-ID and filtered creation use the same PostgreSQL transaction helper
for marshaling, inserting campaign metadata, linking recordings and committing.
Any link failure rolls back the entire campaign. Filtered creation selects all
matching recordings inside that transaction and returns `model.ErrNoMatchingRecordings`
after rollback when there are no matches. Application code uses `errors.Is`,
preserving `NO_RECORDINGS` on the failed operation receipt even when storage adds error context.

## Shared read rules

`operations.QueryFindings` supplies full local finding lists; both REST list
routes use it after their existing transport checks. It shares accepted finding
types, status values, RFC3339 parsing, pagination and storage access with
`ListFindings`. The latter retains its model-facing redaction, output budget,
lookahead row and continuation metadata. `NormalizeFilter` retains existing
preview/export diagnostics; REST keeps its existing error codes and messages.
Campaign-scoped REST queries still resolve the campaign before parsing filters.

REST finding reads use `operations.Finding`, campaign lookup uses
`operations.Campaign`, and REST recording detail uses `operations.RecordingDetail`.
Recording cURL shares the metadata read and selects exchanges through its own
bounded storage query. MCP uses `Preview` with separate body, exchange and output
limits and redaction. HTTP maps raw storage errors to each route's legacy code while
translating application validation, unavailable storage and missing resources.

## Recording application operations

`RecordingCatalog` is an optional capability on the injected recording store.
Narrow preview/import clients still implement only `operations.RecordingStore`.
The API embeds both contracts without redeclaring their methods. Listing,
complete tree retrieval, deletion and incremental export use the same injected
service as recording detail. Application callers independently validate IDs,
pagination and selection input before reaching storage.

`DeleteRecording` and `DeleteRecordingsByPrefix` use one DELETE statement;
foreign keys atomically protect recordings referenced by any campaign status or
by finding evidence. PostgreSQL foreign-key violations become
`model.ErrRecordingsInUse`, retaining the underlying cause. Both operations
translate this to HTTP 409 `IN_USE`. A rejected prefix deletion removes no
recordings or exchanges. The single-record command retains HTTP 404 for an
absent recording and HTTP 204 for successful deletion; other storage failures
keep `DELETE_FAILED` / `DELETE_PREFIX_FAILED` without exposing SQL details.
Prefix validation order, literal escaping and matching SQL are preserved.
`model.ErrRecordingsInUse` is the shared sentinel; `db.ErrRecordingsInUse`
remains an alias for existing consumers. Command errors share `storageError`
with campaign writes, retaining public codes, quota errors and the original cause.

Application exports accept raw host/prefix input and escape it once for storage.
HTTP export performs the same shared validation before temporary-file I/O, then
lets the application writer encode the stream. HTTP owns response headers,
temporary-file cleanup and the request context. The corpus metric reads the
retained recording count independently of deletion responses.


## Explicit campaign recording selection

Creation and editing share `operations.campaignRecordings`. It validates all
UUIDs and duplicates before storage access, canonicalizes IDs, reads metadata
with one `GetByIDs` call, then checks existence in caller order. Unknown IDs
return 404 `RECORDING_NOT_FOUND`; malformed/duplicate IDs return 400
`INVALID_RECORDINGS`. Body payloads are never fetched. The returned ID slice
belongs to the campaign and does not alias request input.

Creation requires 1–1000 IDs. Editing preserves empty selections and selections
larger than 1000 (including campaigns originally created by filter). Quick
creation and filter additions still select inside their own database transaction.

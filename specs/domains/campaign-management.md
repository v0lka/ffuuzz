# Campaign Management

## Overview

Campaigns are the central orchestration entity in FFUUZZ. A campaign defines the configuration for fuzzing runs: which target to test, which recording sessions to use as seeds, which mutation strategies to apply, which anomaly detectors to activate, and how to triage findings. The campaign lifecycle is managed through the Control API and driven by the `engine.Engine`.

## Key Files

| File | Role |
|------|------|
| `internal/model/campaign.go` | `Campaign`, `CampaignConfig`, `CampaignStatus`, `CampaignStats`, `CampaignLimits`, `CampaignProgress` |
| `internal/engine/engine.go` | `Engine.StartCampaign`, `Engine.StopCampaign`, `Engine.StopAll`, `runCampaignSource` |
| `internal/api/campaigns.go`, `internal/api/sse.go` | Campaign commands, reads and statistics stream |
| `internal/operations/campaign_create.go` | Shared ordinary/quick creation, quick preset, name and recording-filter rules |
| `internal/operations/campaign_stats.go` | Shared statistics for REST, SSE and MCP |
| `internal/operations/jobruntime/` | Durable command acceptance, background dispatch, cancellation and drain |
| `internal/model/campaign_status.go` | Shared state classification and permitted campaign transitions |
| `internal/db/campaigns.go` | `CampaignStore` PostgreSQL implementation |

## Core Types

Selected fields from `internal/model/campaign.go`.

```go
type CampaignStatus string
const (
    CampaignCreated  CampaignStatus = "CREATED"
    CampaignStarting CampaignStatus = "STARTING"
    CampaignRunning  CampaignStatus = "RUNNING"
    CampaignStopping CampaignStatus = "STOPPING"
    CampaignStopped  CampaignStatus = "STOPPED"
    CampaignFinished CampaignStatus = "FINISHED"
    CampaignFailed   CampaignStatus = "FAILED"
)

type Campaign struct {
    ActiveRunID  string
    ID           string
    Name         string
    Status       CampaignStatus
    CreatedAt    time.Time
    UpdatedAt    time.Time
    StartedAt    *time.Time
    FinishedAt   *time.Time
    RecordingIDs []string
    Config       CampaignConfig
    Progress     *CampaignProgress
}

type CampaignConfig struct {
    Target          TargetURL
    Limits          CampaignLimits
    Mutations       MutationConfig
    Anomaly         AnomalyConfig
    Triage          TriageConfig
    ExtractionRules []ExtractionRule
}

type CampaignStats struct {
    RunID              string
    CampaignID         string
    Status             CampaignStatus
    TestsTotal         int64
    TestsPerSec        float64
    Timeouts           int
    ServerErrors       int
    LatencyRegressions int
    RegexMatches       int
    LastActivityAt     time.Time
    RecordingSelection RecordingSelectionStats
}
```

## Status Lifecycle

```
CREATED ──► STARTING ──► RUNNING ──► FINISHED  (normal completion)
                  │          │
                  │          └──► STOPPING ──► STOPPED  (user-initiated stop)
                  │
                  └──► FAILED  (seed load or transition error)
```

Status transitions use optimistic locking: `UpdateStatus(ctx, id, expectedOldStatus, newStatus)` returns `(ok, error)`. The where clause in the SQL compares `status = $oldStatus`. If another process changed the status concurrently, the update has zero rows affected and `ok = false`.

Starting a new run (STARTING or RUNNING) writes the new `started_at` and clears
the previous `finished_at` in the same optimistic update. A stale transition
changes neither field. Terminal transitions set `finished_at`. Campaign-wide
test/finding counters and finding history remain cumulative across restarts.
Read campaign or run state to observe these timestamps. The Start response is an operation receipt.


## API Endpoints

| Method | Path | Handler | Description |
|--------|------|---------|-------------|
| POST | `/api/v1/campaigns/quick` | `quickCreateCampaign` | Create a campaign from an origin/path filter with default config |
| POST | `/api/v1/campaigns` | `createCampaign` | Create a new campaign in CREATED state |
| GET | `/api/v1/campaigns` | `listCampaigns` | List campaigns with pagination and status filter |
| GET | `/api/v1/campaigns/:id` | `getCampaign` | Get a single campaign by ID |
| GET | `/api/v1/campaigns/:id/stats` | `getCampaignStats` | Real-time stats: tests, findings by type, rate |
| GET | `/api/v1/campaigns/:id/findings` | `getCampaignFindings` | List findings for a campaign |
| GET | `/api/v1/campaigns/:id/config` | `getCampaignConfig` | Get editable config with masked authentication keys |
| GET | `/api/v1/campaigns/:id/stream` | `streamCampaignStats` | SSE stream of stats updates |
| POST | `/api/v1/campaigns/:id/start` | `startCampaign` | Start fuzzing (CREATED → STARTING → RUNNING) |
| POST | `/api/v1/campaigns/:id/stop` | `stopCampaign` | Stop fuzzing (RUNNING → STOPPING → STOPPED) |
| POST | `/api/v1/campaigns/:id/recordings` | `addRecordingsToCampaign` | Add recording sessions by origin/path filter |
| POST | `/api/v1/campaigns/:id` | `editCampaign` | Update campaign name, recording IDs, or config |
| POST | `/api/v1/campaigns/:id/analyze` | `analyzeCampaign` | Accept a durable batch LLM analysis for the requested finding selection |

### Ordinary and Quick Campaign Creation

`POST /api/v1/campaigns` preserves caller-supplied configuration and explicit recording IDs (1–1000 distinct valid UUIDs). Missing target URL is derived from the first selected recording. `operations.CampaignService.SubmitCampaignCreate` validates through the shared preparation flow and returns a durable operation receipt; the accepted operation saves the prepared campaign.

The `POST /api/v1/campaigns/quick` endpoint creates a campaign from a filter instead of requiring explicit recording IDs:

**Request:**
```json
{
  "name": "campaign name",
  "filter": {
    "scheme": "https",
    "host": "example.com",
    "port": 443,
    "path_prefix": "/api"
  }
}
```

**Behavior:**
- `operations.CampaignService.SubmitQuickCampaignCreate` supplies the existing quick preset (workers=8, rps=50, max_tests=10000, etc.) and uses the same name/config validation and initial metadata as ordinary creation. Ordinary creation retains caller-supplied settings.
- Target `base_url` is auto-derived from `scheme://host:port`
- Calls the optional `operations.CampaignFilterCreator.CreateWithFilter()` which executes in a single transaction: inserts the campaign row, then `INSERT INTO campaign_recordings SELECT FROM recordings WHERE filter`
- REST accepts creation with `Idempotency-Key`, returns HTTP 202 and an Operation. Observe the receipt before reading or starting its reserved campaign ID.
- If no recordings match the filter, the creation transaction rolls back and the accepted operation ends with `FAILED` / `NO_RECORDINGS`.
- Quick creation does not load all selected IDs into memory and is not limited by the 1000-ID explicit-selection bound. Both modes return operation receipts. Use the receipt's `resource_id` to read the campaign after successful creation.
- Name length and filter validation are shared with editing/adding recordings. Prefix characters `%`, `_` and `\` remain literal. Once accepted, creation uses a runtime-owned context and leaves the campaign in CREATED without starting the runner.

**Default config applied:**
| Setting | Value |
|---------|-------|
| workers | 8 |
| rps | 50 |
| max_tests | 10000 |
| req_timeout_ms | 3000 |
| mutations.path_query | true |
| mutations.headers | true |
| mutations.json_body | true |
| mutations.params | true |
| mutations.intensity | 0.6 |
| anomaly.detect_5xx | true |
| anomaly.latency_multiplier | 3.0 |
| triage.confirm_runs | 3 |
| triage.enable_minimization | true |

### Edit Campaign

The `POST /api/v1/campaigns/:id` endpoint updates an existing campaign. All fields are optional; at least one of `name`, `recording_ids`, or `config` must be provided.

**Request:**
```json
{
  "name": "Updated Name",
  "recording_ids": ["uuid-1", "uuid-2"],
  "config": { "target": {"base_url": "http://new-target:8080"}, "limits": {"workers": 4, "rps": 20, "max_tests": 5000, "duration_sec": 0, "req_timeout_ms": 5000}, "mutations": {"path_query": true, "headers": false, "json_body": true, "params": true, "sequence": false, "intensity": 0.8}, "anomaly": {"detect_5xx": true, "latency_multiplier": 2.0, "regex_patterns": ["error"]}, "triage": {"confirm_runs": 5, "enable_minimization": true} }
}
```

**Behavior:**
- Fetches the existing campaign via `GetByID`. Returns 404 if not found.
- Editing is allowed only when the campaign status is `CREATED`, `STOPPED`, `FINISHED`, or `FAILED`. Active campaigns (`RUNNING`, `STARTING`, `STOPPING`) return 409 `INVALID_STATE`.
- If `name` is provided, it is validated (max 255 UTF-8 bytes) and applied.
- If `recording_ids` is provided, creation and editing share complete UUID/duplicate validation, canonicalization and one metadata-only batch lookup. Malformed or duplicate IDs return 400 before storage; unknown IDs return 404. Caller order is retained. Editing still permits an empty selection and selections larger than the creation limit of 1000, so filtered campaigns remain editable.
- If `config` is provided, it is validated via `validateCampaignConfig` and replaces the existing configuration.
- The `updated_at` timestamp is set to the current time.
- Recording links are replaced atomically in a transaction: old links are deleted, new links are inserted.
- Returns 200 with the updated campaign on success.

**Validation rules:**
- At least one field required (400 `INVALID_BODY`)
- Name max 255 UTF-8 bytes (400 `NAME_TOO_LONG`)
- All recording IDs must exist (404 `RECORDING_NOT_FOUND`)
- Config must satisfy all create-time constraints (422 `INVALID_CONFIG`)
- Campaign must be in an editable state (409 `INVALID_STATE`)

## Shared Statistics and Task Ownership

- REST, SSE and MCP obtain HTTP campaign statistics through `operations.Service.CampaignStatus`.
- Statistics include finding counts, execution counters, notifications and seed metadata.
- Finished campaigns calculate throughput using `finished_at - started_at`.
- Recording metadata reads remain best effort; `OnStatisticsError` reports failures.
- `taskSet` owns task admission, concurrency counters, background cancellation handles and shutdown waiting.
- Accepted operations and analysis batches launch through the same tracked background lifetime.
- A batch waits for its polling observer before final persistence and task completion.
- Campaign commands, engine transitions, progress, report projection and SSE share `model.CampaignStatus` rules.
- Restart is allowed from CREATED, STOPPED, FINISHED or FAILED; stop is allowed from STARTING or RUNNING.
- Unknown campaign states cannot transition or be reported as terminal.
- Campaign actions serialize by canonical campaign UUID; unrelated campaigns proceed independently.
- Storage and runner calls execute outside the task lifecycle mutex.
- Accepted operations use the service lifetime and retain their durable idempotency receipts.
- Shutdown interrupts a newly committed receipt if its worker cannot be admitted.
- Pagination shares `operations.ValidatePage`. Legacy REST defaults and upper clamping remain;
  negative values return 400 before list queries reach storage.

## SSE Streaming

The `/api/v1/campaigns/:id/stream` endpoint streams campaign stats to the frontend dashboard:

1. Client opens SSE connection (GET with `Accept: text/event-stream`)
2. Server sends an initial `CampaignStats` JSON payload, then polls every 2 seconds. Ordinary updates are unnamed `data:` frames.
3. A terminal status is sent as `event: done` with its final `CampaignStats` payload.
4. The server closes the stream after the terminal frame.

## Invariants

- Campaign creation does NOT start fuzzing. The campaign is created in `CREATED` state and must be explicitly started via `POST .../start`.
- The engine prepares synchronously inside a runtime-owned background command. REST/MCP return durable acceptance receipts before preparation; callers observe operation status separately from campaign/run state. Start/Repeat retry by request key. Stop retries by immutable campaign/run identity and allocates no journal row.
- Status transitions use optimistic locking. Concurrent `start` and `stop` requests cannot race each other.
- `StopCampaign` cancels the campaign context, which propagates to all workers. Workers drain their current mutation cycle before exiting.
- A new Stop requires the observed run ID, including an accepted Start still awaiting preparation. Repeating a Stop for a retained terminal run returns its reserved receipt and cannot cancel a later run.
- `StopAll` is called during shutdown and transitions all running campaigns to `STOPPING`.
- `CampaignConfig` is stored as JSONB in the database. Go struct tags use `json:"-"` for the struct field and `db:"config"` for the JSONB column to avoid double serialization.
- Campaign editing is allowed only for non-active campaigns (`CREATED`, `STOPPED`, `FINISHED`, `FAILED`). Active campaigns (`RUNNING`, `STARTING`, `STOPPING`) reject edits with 409.
- Editing preserves progress counters (`tests_done`, `findings_total`) — only `name`, `config`, and `recording_ids` are updated.
- Recording link replacement is atomic. The transaction deletes removed links and inserts added links.

## Dependencies

| Package | Used for |
|---------|----------|
| `internal/model` | `Campaign`, `CampaignConfig`, `CampaignStatus`, etc. |
| `internal/engine` | Campaign lifecycle orchestration |
| `internal/api` | REST API handlers |
| `internal/db` | PostgreSQL persistence |
| `internal/metrics` | `TestsTotal`, `FindingsTotal` counters |

## Edge Cases

- **Ordinary Start with no recordings**: The operation ends with `FAILED` / `NO_RECORDINGS` before a run is created. Repeat and frozen Autopilot starts use their own input sources.
- **Start while the campaign is active**: A newly accepted Start with a new key fails its operation with `ALREADY_RUNNING` if the serialized state check observes `STARTING` or `RUNNING` (`INVALID_STATE` for `STOPPING`). Retrying an accepted key with identical arguments returns the original receipt instead of submitting another Start.
- **Stop a retained terminal run**: Returns its reserved receipt without reopening the run or canceling a later one. A new Stop requires the observed `run_id`; an unknown or mismatched campaign/run pair returns `NOT_FOUND`. See the [command contract](../contracts/api-engine.md#commands-and-observations) for historical keyed retries.
- **Campaign finishes (max_tests or duration_sec)**: Transitions to `FINISHED`. The duration deadline cancels active requests and queue waits even after max_tests has stopped generation. Manual stop remains `STOPPED`; reaching the campaign deadline is not a target timeout finding. SSE sends `done` event.
- **Process dies during campaign**: startup recovery reconciles incomplete operations and active runs before admission. Saved completion reasons distinguish interruption from user Stop; uncertain target effects are not blindly replayed.
- **Edit an active campaign**: Returns 409 `INVALID_STATE`. Edit button is hidden in the UI for `RUNNING`, `STARTING`, and `STOPPING` campaigns.
- **Edit with empty body**: Returns 400 `INVALID_BODY` — at least one field must be provided.
- **Edit only name**: Only `name` is updated; `config` and `recording_ids` remain unchanged.
- **Edit only recordings**: Recording links are replaced atomically; `name` and `config` remain unchanged.
- **Edit after campaign completion**: Allowed — a `FINISHED` campaign can be reconfigured and re-started.
- **Remove all recordings via edit**: Allowed — `recording_ids` can be set to an empty array. The campaign must have recordings to start.

## Editing between runs

`CampaignStatus.CanEdit()` permits CREATED, STOPPED, FINISHED and FAILED. STARTING, RUNNING, STOPPING and unknown statuses reject both configuration edits and recording additions. The endpoint tree offers those same four editable states. All commands for one campaign serialize through `operations.Service`; the database repeats the state check under transaction locks before modifying fields or seed links.

Campaign default URLs, quick creation, recording trees and curl exports format origins through `model.TargetInfo.Origin()`. IPv6 hosts remain unbracketed in target fields and receive brackets only in the URL authority; explicit ports and existing DNS/IPv4 behavior are preserved.

## Run history and command identity

`CampaignRun` is persisted separately from editable campaign metadata. Each run retains its configuration snapshot, seed, versions, corpus identity, results and completion reason. Full inputs and prepared plans are retained only when enabled and remain subject to expiry/deletion. Findings retain per-run occurrences; finding replay uses its concrete artifact. See [`../contracts/api-engine.md`](../contracts/api-engine.md) for the authoritative acceptance and cancellation contract.

# REST/MCP → application operations → engine

The CLI creates one `operations.Service`, then injects its capabilities into REST and MCP. The facade composes focused services; transport handlers retain consumer-owned interfaces from their own `capabilities.go`. Neither transport imports `engine`. The `operations.Runner` port is implemented by the engine and wired by CLI.

## Autopilot workspace

The API consumes `AutopilotWorkspace`, injected by CLI, rather than dispatching
engine or role work directly. Its explicit commands and DTOs are registered in
the shared wire-contract catalogue and generated OpenAPI. Planner.Submit confirms
a durable exact turn claim; service-owned execution survives a disconnected
observer. Workspace coordinates between-turn reporting through the existing task
guards. GET, events and SSE never create/resume work. Stop is independently
addressable by task ID/key before a Start receipt is known. Public identities
never grant direct access to private execution inputs.

## Commands and observations

Campaign creation and editing use common name, recording-selection, configuration, LLM-capability and state checks. Commands use a canonical campaign identifier and the shared per-resource control lock. Stores retain atomic edit/state checks to guard against writers outside the service.

A successful REST campaign edit that writes `config` includes optional
`config_revision` in its campaign acknowledgement. It identifies the exact
normalized private config passed to the committed write, before public secret
masking; it is not taken from a later read. Ordinary campaign reads and edits
without `config` omit this field. The editor pins that acknowledgement revision
for later writes. A masked config read cannot establish the revision of its own
previous save, since another writer may have changed a hidden secret.

The engine owns persisted lifecycle transitions. Commands record their outcomes on operation receipts. Campaign and run reads observe persisted state separately, and a read failure does not repeat an accepted command.

REST and MCP accept Start through the same durable command mechanism. REST `POST /campaigns/:id/start` returns HTTP 202, an `Operation` and `Location: /api/v1/operations/<id>` before preparation. Start and Repeat require `Idempotency-Key` (`request_key` in MCP); retries with the same key and arguments return the original receipt. Acceptance reserves the immutable `run_id` before preparation or optional LLM planning. Observe the operation for preparation outcome and the campaign/run for execution state.

An ordinary Start with an empty recording selection fails its receipt with `NO_RECORDINGS` before creating a run. Frozen Autopilot inputs and Repeat use their own input sources.

New Stop requests identify the exact `campaign_id` and `run_id` and require no
request key. REST `POST /campaigns/:id/stop?run_id=<run-id>` returns HTTP 202, an
`Operation` and `Location: /api/v1/operations/<id>`. Start reserves a fixed-size
control row, so Stop can persist its flag through the reserved control connection
pool without inserting a journal row or acquiring a data/control quota lock.
Repeating Stop for the same retained run returns the same receipt, regardless of
an optional legacy key. Changing `run_id` explicitly targets a different run.
Without a run ID, a request can only retrieve an existing historical keyed Stop
receipt. A completed Stop receipt acknowledges durable cancellation intent.
Observe the run separately for finalization. Retention of the parent run or
accepted operation also bounds availability of its Stop receipt.

Native gRPC Stop uses a separate `GRPCStopAction`: its campaign ID already identifies one immutable run. An omitted or empty `request_key` uses the same reserved run control directly, without reading or adding operation-journal rows. JSON `null` and non-string keys are rejected. Nonempty keys retain the legacy lookup and exact `GRPCIDAction` fingerprint, including TLS and the original ID spelling; historical receipts remain readable independently of the current run. Without RunControls, the existing keyed fallback remains mandatory. Start, reproduction and replay keep their required keys. REST still requires one JSON object and `application/json`; `{}` uses the path ID, while MCP requires `id`.

A gRPC Stop receipt acknowledges cancellation intent, not terminal campaign state. Continue observing the campaign after acceptance; retry an uncertain Stop with the same run ID. Operation-status reads retain their journal-first lookup and can fail independently of a successful Stop. The browser uses the keyless path only for Stop; keyed actions retain their existing retry identities.

An accepted gRPC Start or reproduction refused by execution capacity retains a
`FAILED` receipt with the public `RESOURCE_LIMIT` category. Looking up or retrying
the same request key returns that receipt without executing the action again.

Canceling the observing HTTP/MCP request stops observation. Accepted work belongs to the runtime; explicit Stop controls its preparation and execution. A timed-out command response is an uncertain observation: retry Start/Repeat with the original key and Stop with the original run identity, rather than creating a new action.

MCP numeric request IDs and cancellation IDs use the SDK's exact `int64`
representation; integer-valued decimal/exponent forms share the same identity.
Fractional and out-of-range IDs are rejected, and string IDs remain distinct.
The [SDK patch](../../third_party/SDK-PATCH.md) scopes exact decoding to protocol
identifiers without changing application parameters or accepted-job ownership.

Creation, filtered quick creation and recording edits share preparation in `operations`. Transport adapters decode the existing wire forms and map application errors to their protocol. Ordinary lists and dashboard/timeline projections may use explicit query ports without putting every read through the facade.

## Crawl acceptance

REST `POST /crawl` and MCP `start_crawl` use `SubmitCrawlStart`. REST requires
`Idempotency-Key` and returns HTTP 202 with an `Operation` (`kind=start_crawl`)
and `Location: /api/v1/operations/<id>`. A completed receipt supplies the crawl
job ID in `resource_id`; discovery progress is read from `/crawl/:id/status`.
The service freezes the supplied configuration, validates it before acceptance,
and preserves the existing MCP fingerprint representation. Equivalent keyed
retries return the same receipt. Observer cancellation does not cancel accepted
work. Crawl Stop retains its explicit job identity and existing control path.
Browser selection belongs to tracked startup, before creating the crawl job.
On macOS, automatic selection requires publisher-verified Google Chrome;
`FFUUZZ_CHROME_PATH` explicitly trusts an absolute Chrome/Chromium executable
without publisher verification. Other platforms retain `PATH` discovery with
the same unverified status. Unverified selection logs a warning without paths.
The selected canonical installation is rechecked before browser launch, without
switching to a different candidate. Detection failure completes the operation
with `CRAWL_BROWSER_UNAVAILABLE`; HTTP mode performs no browser discovery.
With robots checks enabled, HTTP 429 and 5xx from robots.txt stop discovery
before login or page traffic. HTTP traversal processes URLs by minimum depth.
A redirect retains the current depth, while a link from the response body adds one.
Browser Fetch Metadata gates target credentials independently of discovery
scope. The proxy forwards those credentials for same-origin browser traffic
and direct top-level navigation to the target. The same decision controls
whether a target response may modify the browser session. Recorded evidence
retains the original response headers. Browser jobs with additional
origins require metadata, so authenticated browser discovery across origins
uses HTTPS or a loopback target.

## Statistics and observers

`CampaignStatus` supplies fresh campaign state and statistics, including notifications, current recording-selection metadata and retained counters, for MCP reads. `CampaignStatistics` shares a short-lived statistics snapshot across REST and SSE observers. It caches encoded statistics only, then gives each reader an independent decoded object. It does not cache private campaign configuration.

`recording_selection` reports the current editable campaign selection:
`selected`, `found`, `exchanges` and `available`. It does not measure sent traffic.
If metadata cannot be read, `available=false`, `selected` remains known and the
other counts are zero. `execution.corpus.sessions/exchanges` describe the sealed
inputs for one execution; `execution.requests_sent` measures actual traffic.

The cache retains at most 64 entries/8 MiB for one second and allows at most 16 shared loads. Shared loads are tracked for service shutdown and have two-second deadlines. Observer cancellation does not cancel another observer's load. Start, stop and edit commands invalidate entries and fence in-flight loads before and after mutation. Invalid or failed loads are not cached.

Request and internal read deadlines share `504 TIMEOUT`; cancellation uses the existing `499 CANCELED` mapping even while the parent request remains active. Timeout diagnostics warn instead of logging an internal error. Other internal failures retain their endpoint-specific error codes and HTTP 500.

HTTP SSE owns its stream context and bounded observer admission. HTTP shutdown cancels streams before draining handlers. Stream observation, durable job acceptance and execution stop are separate contracts.

## Persistence and failure

`campaignRow.toModel` rejects empty, non-object or type-invalid saved configuration. Invalid optional measurements become unavailable rather than partially trustworthy. Application/storage causes remain available internally while public errors omit SQL and file paths.

Startup recovery errors prevent the application from accepting requests. On
shutdown, accepted operations retain a bounded window for their final SQL writes.
See [runtime ownership and shutdown](../architecture/layers.md#composition-and-lifetime).

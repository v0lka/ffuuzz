# CLI → Infrastructure

## Overview

The CLI package (`internal/cli/`) is the composition root that wires all infrastructure components together at startup. It depends on every infrastructure package and creates the concrete implementations that boundary packages consume.

The current entry point is `serve.go:buildRuntime`: storage → engine preparation
→ history recovery → `runtime_autopilot.go:prepareAutopilot` → capture → operations
→ transports. TaskService recovery completes synchronously before any listener
or reproduce worker starts. Its optional `app.Components.Autopilot` lifecycle
port closes admission/cancels contexts and drains before database cleanup. This
runtime construction performs no automatic model/role/target dispatch. Public
autopilot routes are always registered; when the startup `AutopilotEnabled`
setting is disabled, they return `503 AUTOPILOT_UNAVAILABLE`. Startup validates
all four embedded role profiles and fails closed on an invalid catalog.
RoleFactory requires explicit application ports.
Recovery failures log fixed `component=autopilot`, `stage=recovery` and an
allowlisted category; private cause text is omitted. After successful recovery,
startup attempts one snapshot-compaction batch through `TaskService.Compact`
(100 rows, ten-second timeout). The runtime's `Refresh` worker repeats one batch
per minute, including when public autopilot admission is disabled. Maintenance
errors warn with a fixed category and retry on a later tick; they do not fail
startup unless its context is canceled. Runtime cancellation reaches the active
call, and both TaskService and Refresh drain before database cleanup, within the
runtime shutdown budget. No catch-up drain or task-history deletion is added.
After operations construction, `prepareAutopilotPlanner` composes native Planner,
RoleFactory, Recon, managed HTTP Fuzzer, active Triage and snapshot-bound Reporter.
TaskService owns their lifecycle; Workspace retains the application orchestration
capability. CLI does not retain duplicate copies of their internal graph.

`autopilot_agent.go` binds the saved backend and `AdmitModel` for every executor
and auxiliary model-call purpose. Context is an explicit constructor bound shared
with each fresh tracked ContextWindow; profiles cannot select another model or
inherit ambient SDK tools.

`autopilot_recon.go` constructs the Workspace callback for
`autopilotadapter.ImportReconInputsAt` and its two scoped Recon readers. Import
checks private scope metadata, publishes the bounded redacted immutable manifest
and, when available, separately retains private execution bytes for at most
24 hours. It preserves Workspace's inventory ID, publishes private bytes before
the manifest and reuses the first saved capture on retry. Import does not select
snapshots, Start work or call a model; the user selects inputs separately.

Task-owned Fuzzer runs use `TaskService.BindTraffic` before dispatch. Accepted
jobs and Engine roots preserve the trusted guard and frozen-input descriptor
across observer/background boundaries. The preparation hook links exact
operation/campaign/run ownership before effects; execution never rereads mutable
recordings or claims the manual reproduction queue.

`autopilotTriagePorts` constructs one preparer, exact-claim executor and AttemptHost
graph. Source comes from the first published evidence snapshot, never recapture.
The private metadata-only verifier is separate from this graph: it reads the
exact journal source, never fills missing legacy size from live data, and grants
no execution authority. Its caller supplies the normal request/runtime lifetime;
it creates no independent background worker or drain lease. See the
[metadata contract](autopilot-roles.md#journal-bound-artifact-metadata-observation-8323).

`attemptArtifactPreparer` checks exact journal ownership/source and invokes one
FindingService preparation port. The result binds task/attempt identity to
validated opaque in-memory bytes, exposes only metadata and is neither cached
nor persisted by the adapter. `Config.PreparedReproduction` selects the shared
Engine. Delivery binds TaskService's exact live claim guard before consumption;
operations and Engine both join drain and use the configured shared client,
memory budget and global/task controllers. Sources are not reopened and manual
queue/statistics writes remain separate. See the
[delivery contract](autopilot-roles.md#prepared-input-delivery-to-the-existing-evaluator-8325).

AttemptHost registers/counts ownership before claim/preparation and retains it
through cancellation, actual I/O exit and bounded settlement. Its short-lived
runner closure owns the opaque input and maps evaluator measurements to the
journal contract. TaskService keeps the binding through final persistence
using its private control lease during shutdown. CAS/lost-acknowledgement
retries settle metadata only, and unconfirmed persistence fences the task.
Orphans and retained results reconcile without dispatch. Admission retries only confirmed revision conflicts, at most
five times with the same permit identity before effects; unknown outcomes stay
fenced. The four active attempt tools use owned finding/run/count or
attempt references; validation and cleanup use journal facts rather than manual
reproduction state. See the
[settlement](autopilot-roles.md#trusted-execution-result-settlement-833),
[lifecycle](autopilot-roles.md#owned-attempt-lifecycle-and-reconciliation-834) and
[active Triage](autopilot-roles.md#active-triage-role-tools-835) contracts.

`autopilot_report.go` constructs `autopilotadapter.NewReportCapturePorts` from
existing application/read capabilities. The adapter reads exact saved runs,
complete persisted finding–run membership (including deleted finding details)
and safe evidence. Workspace retains the capture ports; Reporter gets four
read-only snapshot-bound tools with exact run statistics and bounded attempt
pages, without private execution authority. Between quiescent Planner turns,
Workspace captures the source, prepares its Reporter plan, runs native
Planner/RoleFactory, then publishes advice or factual fallback and separately
finalizes. Publication seals exact final JSON and late accounting; retries use
metadata without inference. See the
[report contract](autopilot-roles.md#implemented-reporter-and-report-publication-9).

Constructing these capabilities dispatches no task, role, model or target work.
Explicit user commands wake Workspace; recovery and observation never resume
effects. Controlled SQL/SDK/Engine tests use model fixtures and synthetic target
transport; selected-model quality and public release have separate acceptance
gates. Current lifetime guarantees are defined in
[application boundaries](../architecture/layers.md).

## Interfaces and initialization

The CLI selects concrete implementations; consuming services define their ports.
Compile-time assertions in `runtime_storage.go` require the full runtime's
recording management, bounded reads, campaign edits, counters and timeline
capabilities. Partial application profiles may omit optional capabilities.

The current construction order in `serve.go:buildRuntime` is:

| Stage | Current owner and dependencies |
| --- | --- |
| Configuration | `config.Load`: CLI > environment > `.env` > defaults |
| Storage | `runtime_storage.go:openStorage` opens the runtime-owned database and constructs stores |
| Execution | `runtime_execution.go:prepareEngine` creates corpus, artifact budget, LLM registry, shared traffic and Engine; `engine.NewEngine` receives stores, corpus, artifact directory, logger and options |
| Recovery | `runtime_storage.go:recoverHistory` reconciles accepted histories before listeners or workers |
| Autopilot | `runtime_autopilot.go:prepareAutopilot` constructs and recovers TaskService |
| Capture | `runtime_execution.go:prepareCapture` constructs resolver, recorder, CA store and proxy |
| Application services | `runtime_operations.go:prepareOperations` creates one `operations.Service`, injecting storage, execution, history and backend-resolution capabilities |
| Transports | `runtime_transports.go:prepareTransports` passes the same service to `mcp.New` and `api.NewServer`, with `settings.New`, narrow query capabilities, health, access policy and embedded assets |

LLM analyzers are resolved by the application backend registry; Engine does not
receive an `llmTriager` constructor argument. API configuration uses `Operations`
and `Settings`, rather than direct Engine/LLM/artifact-path fields. Artifact
storage belongs to the application and execution consumers, not an
`api.ArtifactStore` interface.

Construction starts no listener or model inference. `app.Runtime.Run` owns
listener/worker startup and the configured refresh/grouping loops.

## Data flow

```text
config -> runtime-owned database -> stores and query projections
                                -> corpus / Engine / gRPC / crawler / capture
                                -> shared operations.Service
                                      -> REST capabilities
                                      -> MCP capabilities
settings.Service --------------------> REST settings capability
app.Runtime -------------------------> admission, start, cancellation and drain
```

## Shutdown

See [runtime ownership and shutdown](../architecture/layers.md#composition-and-lifetime)
for the shared ordering, deadlines and final SQL writes. Within the proxy
component, the runtime asks the proxy to drain before closing its capture
recorder. The [desktop profile](../infrastructure/desktop-runtime.md) can
supply `DatabaseProcess` for the PostgreSQL process it owns. For external
PostgreSQL, the runtime releases only its SQL connections.

The optional `OnShutdownProgress` observer reports only the phase, elapsed time
and whether the shared drain budget has ended. CLI writes these observations
to its existing stderr logger. Extended drain retains mandatory cleanup
ownership; it is not a successful shutdown or an additional timeout. Observer
callbacks must return promptly; a callback panic cannot interrupt cleanup.

## Breaking Change Checklist

- [ ] Does the new component depend on a store that hasn't been created yet?
- [ ] Are construction dependencies and recovery-before-listeners preserved?
- [ ] Are admission/cancellation before drain, component-local ordering and database-last cleanup preserved?
- [ ] Does a construction failure return through runtime cleanup before serving?
- [ ] Does the new component need graceful shutdown support?

## Related

- [`api-engine.md`](api-engine.md) — API → Engine boundary
- [`api-db.md`](api-db.md) — API → DB boundary
- [`proxy-recorder.md`](proxy-recorder.md) — MITM → Recorder boundary


### Managed local engine

`prepareEngine` constructs a lazy `localmodel.Manager` and passes its narrow
connection/readiness/transport capability to `llm.Registry`. Only managed profiles
use it; external profiles retain their own endpoints. `app.Components.LocalModel`
owns setup/load cancellation and engine drain. CLI routes the private worker
entry before normal configuration initialization so it cannot start another app
or open a database. The worker watches its parent pipe and reaps its exact native
child on EOF, including an unclean parent exit. No installation or inference
occurs in startup construction. See
[managed runtime](../infrastructure/local-model-runtime.md).

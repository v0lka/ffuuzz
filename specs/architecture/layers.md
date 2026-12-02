# Application boundaries and dependency direction

FFUUZZ is a Go application with REST, MCP and proxy adapters. Its packages do not form a strict four-step chain: application services depend on consumer-owned ports, while the CLI selects concrete implementations. Go's `internal` visibility rule prevents imports from unrelated module trees; it does not enforce the project's architectural layers. `internal/app/architecture_test.go` checks those directions recursively, including newly added subpackages.

## Composition and lifetime

`internal/cli` is the composition root. `buildRuntime` constructs stores, replay and campaign services, the crawler, configuration editor and transport adapters. REST and MCP use the same `operations.Service` instance. The facade preserves composition compatibility; handlers and tools retain narrow capability interfaces grouped by responsibility, rather than retaining the full facade. Store projections used for dashboard, catalog and timeline reads are explicit query interfaces.

`internal/app.Runtime` owns admission, cancellation and cleanup. It verifies
PostgreSQL runtime ownership before starting producers and periodically while
running. The database owns one five-second SQL probe budget; concurrent observers share that probe, and canceling an observer only ends its wait. Runtime supervision adds no competing shorter deadline. A failed probe, missing lock or lost owner session still takes the normal shutdown path; unknown ownership never becomes a successful check.

1. Close admission and cancel execution, then drain components concurrently.
   The shared shutdown deadline bounds this initial wait.
2. Before closing SQL pools, join manual browser capture and preserve the bounded
   final-write windows for operations, Autopilot, the HTTP engine, native gRPC
   and the crawler. The HTTP engine keeps its window through the pending write
   queue drain.
3. If the runtime owns the PostgreSQL process, wait for SQL pool closure to
   return, then stop that process with a fresh 30-second budget.

`Runtime.Close(ctx)` bounds the caller's wait while the runtime continues
its owned cleanup.

Startup construction has a three-minute total deadline. Database connection, migrations and selected recovery stages also have tighter bounds. A startup recovery error prevents serving; partially constructed components are cleaned up using a fresh shutdown context.

CLI composes the optional manual browser capture owner from its process, proxy
and storage ports. Its capture sessions have their own lifecycle. See
[manual capture](../domains/manual-browser-capture.md).

`browserinstall` is shared leaf infrastructure for executable discovery and macOS
publisher verification. Manual capture and crawling keep their own process,
profile and cancellation lifecycles; neither imports the other for discovery.

## Responsibilities

| Area | Packages | Responsibility |
| --- | --- | --- |
| Entry and transports | `cli`, `api`, `mcp`, `mitm` | Composition, request decoding, access checks, protocol errors and public views |
| Application operations | `operations` | Shared validation, commands, bounded queries, accepted-job receipts and idempotency |
| Autopilot | `autopilot`, `autopilot/contract`, `autopilot/policy`, `autopilot/roles`, `autopilot/planner`, `autopilot/recon` | Durable tasks, scope/budgets, Planner/role execution, active Triage, immutable reports and Workspace |
| Autopilot integration | `autopilotadapter` | Recon import/private capture, read-only Reporter capture and shared bounded finding-evidence projection |
| Saved configuration | `settings`, `config` | Atomic file editing; shared setting rules and startup precedence |
| Campaign execution | `engine`, `corpus` | Run preparation, sealed input snapshots, scheduling, workers, controls and publication |
| Analysis | `mutate`, `anomaly`, `triage`, `stateful` | Mutation, detection, confirmation and minimization |
| Shared contracts | `model`, `controlapi`, `traffic` | Execution data, explicit public campaign view and shared protocol traffic admission |
| Infrastructure | `db`, `replayer`, `store`, `recorder`, gRPC packages | SQL, network replay, CA storage and recording |
| Supporting services | `llm`, `localmodel`, `findingreport`, `artifactio`, other helpers | Model connections, redacted reports and confined artifact publication |

HTTP campaigns can opt into Isolation Forest or prepared local Qwen embeddings. Production pauses offline ML triage and clustering while keeping their history readable.

## Contracts and guarantees

- Consumers define the interfaces they need. `db` implements storage ports without being imported by `operations`, `engine`, `anomaly` or `triage`.
- Application errors express application categories; HTTP status selection belongs to `api`. SQL and filesystem details do not become public error messages.
- `campaignRow` owns SQL representation and JSONB decoding. `model.Campaign` holds working configuration and counters. `controlapi.CampaignView` explicitly selects public fields. Invalid saved configuration returns an error instead of a partially decoded campaign.
- Application services validate and serialize campaign changes. The runner owns persisted campaign transitions. See [commands and observations](../contracts/api-engine.md#commands-and-observations) for the REST and MCP acceptance guarantees.
- `triage.SessionReplayer` consumes shared model types and a per-request timeout. `ReplayIsolatedSession` owns fresh cookies, variables and client state in the replay adapter; triage does not import that adapter.
- Accepted operations belong to the runtime. Recovery marks uncertain interrupted work instead of repeating external effects.
- `model.CampaignRun` represents one persisted execution. See [run history and retained inputs](../domains/campaign-management.md#run-history-and-command-identity). Finding reproduction uses its concrete replay artifact, whose schema version 2 stores mutation seeds as decimal strings.
- Finding publication coordinates committed SQL state and confined artifact files with recoverable publication states. Availability is not inferred solely from a filename.
- PostgreSQL enforces retained-row and logical-byte quotas. Statement triggers reduce accounting work, but the shared `storage_budget` row still serializes writers. `BenchmarkQuotaMixedContention` measures this tradeoff; removing the lock without preserving quota and lock-order guarantees is not an approved optimization.
- [Shared REST/SSE statistics loads](../contracts/api-engine.md#statistics-and-observers) belong to the runtime. MCP reads fresh state.

## Autopilot

### Current state

CLI composes TaskService, RoleFactory, native Planner, Recon, managed HTTP Fuzzer,
active Triage, Reporter and `autopilot.Workspace`. Workspace's REST/SSE routes and
React task screens are implemented. Public admission remains gated by the
startup-only, default-true `AutopilotEnabled` setting; construction, recovery and
observation do not launch roles or inference.

`localmodel` supplies explicit reviewed-asset preparation and lazy managed
inference on macOS arm64 with Qwen3.5-9B Q5_K_M and
llama.cpp b11669; external connections remain a separate mode. See the
[managed runtime](../infrastructure/local-model-runtime.md).

See the [acceptance scope](../domains/autopilot.md#acceptance-scope)
for the distinction between application checks and model evaluation. Offline ML
triage and clustering remain paused.

### Current ownership and composition

The task application service defines its storage port in `autopilot/contract`.
The service also consumes pure `traffic` primitives for trusted task bindings;
engine/operations/replayer preserve this metadata without importing autopilot.
SQL imports the task/budget contracts, never the `autopilot` facade. Recursive architecture
checks cover this boundary. CLI constructs `Database.NewAutopilotStore()`
with data/control pools, creates TaskService and completes recovery before
listeners/producers. The optional lifecycle port in `app.Components` closes
admission and drains TaskService before database closure. Workspace's REST/SSE
adapters and role tools use scoped application capabilities.

RoleFactory consumes narrow preparation, tool, result-validation and cleanup
ports. The `autopilot/roles` package validates profiles/contracts and invokes
native sp4rk through a caller port; it imports no concrete model, SQL, engine
or transport adapter. CLI composes the saved-backend `AgentCaller`, explicit
context bounds and the shared model budget binding. Production startup checks
the trusted profiles without launching a child or installing fake role tools.
The real Recon adapter projects explicitly selected SQL metadata into immutable
redacted inventories; its readers and result verifier consume only task-owned
snapshots. `autopilotadapter.ImportReconInputsAt` owns private route normalization,
source import and the paired private execution capture. CLI constructs its
Workspace callback and retains the existing Recon role/scoped-tool wiring.
SQL implements the narrow `autopilot/contract` metadata/private-input ports.
Imports preserve the caller's stable inventory ID and derived execution ID,
publish private bytes before the manifest and reuse the first saved capture on
retry. Only the existing execution-unavailable category permits a read-only
fallback. Import does not select inputs, start work or change task authority.
Fuzzer consumes model-independent ports defined by autopilot; CLI supplies shared
campaign validation, exact operation/run reads and immutable source/target masks.
The existing operation preparation hook commits ownership and binds the HTTP
guard before effects. The engine consumes a trusted model context contract and
does not import autopilot. CLI also composes active Triage and immutable Reporter
projections through their role-host ports. Reporter read projections live in
`autopilotadapter`: exact run IDs, historical finding membership (including deleted
details), closed metadata, evidence bounds and application-error translation.
Its shared `ProjectFindingEvidence` also supplies the existing CLI Triage adapter;
the pure projection does not admit effects or establish task ownership. CLI keeps
construction, while autopilot retains selected task/plan/run ownership, report
admission, snapshots/seals, budgets, Stop and finalization.

Delegation provenance and a single dispatch claim are committed before SDK
work; one collector owns each result channel, and duplicate observers read
persisted state. Exact tool names are enforced at advertisement and invocation.
Result/reference verification and deterministic cleanup belong to application
ports, while TaskService owns the commit and unknown-resource fences. A private
admitted-worker control lease permits cleanup observations/settlement during
shutdown drain, without admitting new effects.

Planner chooses steps through sp4rk Conductor; application code owns durable
action identity, permissions, shared budgets, resource ownership, Stop and
commit fences. SDK events/cache/blackboard are not the authoritative task
journal. `app.Runtime` continues to own process admission, cancellation,
ownership and draining; TaskService participates in that lifetime.

## Wire contracts

`specs/contracts/control-api.openapi.json` is generated from Go wire types by `go run ./cmd/controlapi`. The `controlRoutes` catalog in `internal/api/wire_contract.go` supplies both Gin registration and wire declarations. `go run ./cmd/controlapi -check` detects stale output; `TestControlContractCoversRegisteredRoutes` checks that all registered `/api/v1/` routes match the declarations and generated paths. Route coverage does not prove that every semantic constraint is fully expressed by OpenAPI. The frontend generates compatible types from this document and retains runtime validation for critical responses and events. Adding a root type extends generation without maintaining another field list.

## Dependency rules

Only CLI composition may import `autopilotadapter` from outside that package.
The adapter and its descendants may import their own tree, `autopilot`,
`autopilot/contract`, `operations` and `model`, plus the exact `autopilot/recon`,
`autopilot/policy` and `endpoint` packages needed by Recon import; concrete DB/engine, transports,
CLI and model-runtime packages remain excluded. The task and execution cores
never import this adapter. Recursive architecture tests enforce both directions.

Production packages outside `cli` must not import `cli`. Only transport packages and the CLI may depend on their corresponding transport packages. `model`, `traffic` and `app` do not import other internal packages. `operations` must not import `db`, `engine` or a transport. SQL adapters depend on `operations/contract` and `operations/jobruntime`, not the root application facade; the architecture test enforces this boundary. `anomaly` and `triage` must not import the concrete replay adapter. Rules apply to package descendants as well as exact import paths. Tests and fixtures may compose adapters to verify the contracts.


Managed local inference adds `localmodel` as a standard-library-only asset/process
owner. CLI injects it through the LLM readiness/transport port and API management
capability; `app.Runtime` owns cancellation/drain, including partial construction.
Model tools cannot download assets or choose executables. See
[managed runtime](../infrastructure/local-model-runtime.md).

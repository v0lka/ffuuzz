# Engine

## Responsibility

Orchestrates fuzzing campaigns: manages the campaign lifecycle, spawns and manages worker pools with rate limiting, runs a background reproduce worker for finding validation, and performs vulnerability grouping on confirmed findings at campaign stop.

## Key Types and ownership

`Engine` owns active campaign runtimes, preparation/execution resources, traffic
admission, artifact publication and reproduction shutdown. Durable execution
history belongs to `model.CampaignRun` through `RunStore`.

Selected consumer-owned storage contracts from `internal/engine/engine.go`:

```go
type CampaignStore interface {
	RunStore
	UpdateTrafficStats(context.Context, string, model.ExecutionStats) error
	UpdateExecutionStats(context.Context, string, model.ExecutionStats) error
	UpdateStatus(ctx context.Context, id string, oldStatus, newStatus model.CampaignStatus) (bool, error)
	IncrementTests(ctx context.Context, id string, testsDelta int) error
	List(ctx context.Context, statusFilter string, limit, offset int) ([]model.Campaign, error)
}

// FindingStore defines the finding operations needed by the engine.
type FindingStore interface {
	CaseFindingStore
	PendingGroupingStore
	ReproductionStore
}

// ArtifactStore defines the artifact operations needed by the engine.
type ArtifactStore interface {
	SetPublication(context.Context, model.Artifact) error
	GetByFindingID(ctx context.Context, findingID string) (*model.Artifact, error)
}
```

`SeedLoader` supplies sealed corpus sources. Workers own scoped preparation,
observation, verification and accounting stages; `WorkerConfig` and their current
assembly are defined in `internal/engine/worker_assembly.go`. LLM finding
analysis and durable batch jobs belong to application services, not this engine.

## Public API

### `NewEngine(campaigns, findings, artifacts, corpus, artifactDir, logger, options ...EngineOption) *Engine`
Constructs the engine from consumer-owned stores, a `SeedLoader`, artifact directory, logger and explicit options. There is no finding-analysis `llmTriager` constructor argument. The optional payload resolver prepares a finite LLM mutation plan before execution; it does not enable automatic post-campaign finding analysis.

### `StartCampaign(ctx context.Context, campaign *model.Campaign) error`
Starts a fuzzing campaign. Validates stored request/duration budgets before reserving resources or changing status, then transitions CREATED → STARTING → RUNNING. Seals the selected inputs, prepares the mutation pipeline and endpoint planner, then passes the same `preparedRun` to execution. Recorded status metadata is keyed by each exchange method/path; fresh controls remain responsible for comparative detection. Returns an error if seed loading fails, no seeds exist, or status transitions fail.

### `StopCampaign(ctx context.Context, id string) error`
Delivers cancellation to an owned starting/running campaign before status persistence can block, then requests STOPPING. Owned preparation/execution drains before terminal measurements are committed.

### `StopAll(ctx context.Context) error`
Cancels all running campaigns and the reproduce worker. Used during graceful shutdown. Transitions each campaign RUNNING → STOPPING.

### `IsRunning(id string) bool`
Thread-safe check whether a campaign is currently managed by the engine.

### `StartReproduceWorker(ctx context.Context)`
Spawns the background reproduce-finding polling goroutine. Called once at application startup.

## Internal Flow

### Preparation, execution and completion

```text
Accepted run identity / saved campaign configuration
    → reserve CampaignRun and resources
    → seal corpus and prepare mutation/planning/control context
    → bounded scheduler and scoped workers
    → mutation → observation → controlled verification → accounting/publication
    → drain owned work → persist terminal run measurements and reason
```

The engine owns persisted lifecycle transitions. Application command receipts
and actual run state are observed separately. Later recording cannot change an
active sealed source. Exact finding artifacts remain the input for reproduction.
Workers retain the corpus lease while processing a task and release observation
buffers and candidate resources after their scopes finish.

### Finding analysis is separate

Finishing or stopping a campaign does not automatically submit an LLM batch.
Explicit REST/MCP analysis requests enter `operations.AnalysisService`.
`StartAnalysisBatch` accepts a durable `model.AnalysisJob` with item progress,
idempotency, cancellation/retry and recovery; individual items use the prepared
redacted evidence contract. See [triage](../triage.md) and
[LLM workflows](../../infrastructure/llm-providers.md).

## Adaptive Intensity & Feedback

`IntensityTracker` tracks all supported operator prefixes from
`internal/engine/intensity.go`, including structured, sequence and LLM operators.
Its multiplier is `1 + min(productivity * 1.5, 1) + exploration`, capped at 2.5;
exploration is 0.5 for fewer than ten applications. Access is mutex-protected.

`SeedInterestTracker` in `internal/engine/feedback.go` rewards response novelty
and findings and provides normalized weights. Error/shape novelty applies the
bounded normalization in `response_novelty.go`; raw body hashes are not the
complete current policy. Positive seed weight and exploration avoid permanently
excluding an unproductive seed; they do not promise exhaustive coverage in a
finite campaign.

Run assembly prepares dictionary, pipeline and adaptive tracking before workers
start. `WorkerConfig` in `internal/engine/worker_assembly.go` assembles scoped
processing stages; see `run_assembly.go`, `run_scheduler.go` and `worker.go`.

## Rate Limiting

Shared traffic admission applies at actual network execution, including
preparation, candidates, controls, confirmation, minimization, redirects and
transport retries. Scheduler limits do not replace per-send admission.
Campaigns share application-wide traffic limits; configured defaults and
validated campaign budgets determine effective admission.

## Reproduce Worker

`Engine.StartReproduceWorker(ctx)` owns the existing reproduction queue lifecycle.
It claims a saved job, verifies the concrete artifact and timeout/criterion,
executes bounded replay, then persists the outcome through the reproduction
store. `StopAll` cancels/drains owned reproduction together with campaigns.
Cancelled, failed or incomplete observations must not become a negative detector
verdict. Task-owned prepared reproduction has its own claimed identity and
admission; it is not an automatic LLM batch or an unowned queue write.

Failed or cancelled reproduction retains the effective comparison count with
its partial measurements. The originally requested count is a fallback only
when no effective count has been established.

## Invariants

- `model.RequestTimeout` owns the 1..120000ms campaign/artifact budget and validates before multiplying units. Legacy artifact zero uses the existing 10s fallback only where the finding format permits an omitted criterion; controlled timeout/server-error/formal findings still require an explicit positive timeout.
- `model.CampaignDuration` owns the 0..86400s duration bound and validates before conversion. Zero disables the duration deadline; application validation still requires a positive test count or duration.
- The fuzz loop uses one context deadline for generation, queue waits, active replay, confirmation and minimization. It also applies after max_tests stops generation while workers are still active. Duration starts at the fuzz loop, after corpus startup; final persistence retains its own bounded contexts.
- Duration expiry produces FINISHED, explicit parent cancellation produces STOPPED, and actual execution/persistence failure produces FAILED. Caller cancellation is retained as replay context provenance and cannot become a target timeout finding.
- Task queue cancellation and deadlines use the caller context; the queue has no separate timer channel.

- The engine tracks active `campaignRuntime` instances under its mutex; durable campaign/run observations come from their storage contracts.
- Preparation observes its caller context and owned stop signal. Accepted application work has runtime ownership independent of an observing HTTP request; this does not make direct engine preparation immune to caller cancellation.
- `StopAll` closes admission, cancels queued/prepared reproduction and active campaign runtimes, then waits for owned work and completion draining within the shutdown context.
- Terminal status and reason are derived from execution outcome after draining. An explicit stop is not converted into a successful FINISHED fallback.
- Campaign context cancellation is the primary stop mechanism. Workers check `ctx.Done()` in their loop and between operations.
- `IntensityTracker` multipliers are capped at 2.5x. No operator ever receives more than a 2.5x boost regardless of productivity.
- Seed-interest reads provide a minimum/default positive weight; finite campaign budgets do not guarantee that every input will be selected.
- When only one seed exists, epsilon-greedy degrades to uniform random (no weighted selection possible with a single seed).
- Final and periodic grouping share the required `PendingGroupingStore` contract and bounded `GroupPendingFindings` implementation. Final grouping runs after execution; the CLI loop handles one batch per tick.

## Dependencies

| Package | Used for |
|---------|----------|
| `internal/anomaly` | `Detector`, `MultiDetector`, `BaselineEntry`, `AnomalyHit` |
| `internal/corpus` | `Manager` for seed loading and baseline computation |
| `internal/model` | `Campaign`, `CampaignConfig`, `CampaignStatus`, `Finding`, `Artifact` |
| `internal/mutate` | `Pipeline`, `PipelineResources`, `SeqMutator`; settings use `model.MutationConfig` |
| `internal/replayer` | `Replayer`, `ExchangeResult`, `WorkerContext`, `ExtractionRule` |
| `internal/triage` | Formal confirmation, minimization, severity, categorization and grouping |
| `internal/metrics` | `TestsTotal`, `FindingsTotal` |

## Edge Cases

- **No seeds for campaign**: an ordinary Start with no selected recordings fails with `NO_RECORDINGS` before creating a run. If a run has entered STARTING and its prepared corpus is empty, preparation fails and that run is finalized as FAILED.
- **RPS = 0**: effective admission still respects shared runtime traffic limits; it is not permission to bypass application-wide accounting.
- **Worker count not set**: Defaults to 4 workers.
- **MaxTests and DurationSec both 0**: application entry points reject an unbounded campaign; do not use this combination as a public indefinite-run mode.
- **Reproduce worker encounters corrupt artifact**: Logs error and marks reproduce status as FAILED. Continues polling.
- **Duplicate findings**: `ExistsBySignature` avoids repeated verification for known findings. The store serializes inserts for the same campaign and signature with a transaction lock and rechecks for an existing row. A finding can still be observed in more than one run.

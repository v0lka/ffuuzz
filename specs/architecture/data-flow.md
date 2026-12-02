# Data flow and ownership

## Recording and import

The proxy forwards HTTP/HTTPS traffic and supplies captured exchanges to `recorder.Recorder`. `DBRecorder` normalizes endpoint paths, observes the endpoint resolver and atomically appends exchanges through its storage port. At most eight synchronous writes run concurrently, with a five-second admission/write deadline. A return value acknowledges completed storage, not admission to an asynchronous queue. Standalone proxy mode can instead write JSONL under its file lock.

HAR/OpenAPI imports and crawling enter through application operations and their existing services. Imports validate and bound external input before persistence. PostgreSQL arbitrates duplicate recording IDs with `ON CONFLICT`; only the successful insertion writes that session's exchanges in the same transaction. Crawling and replay use their explicit network scope and traffic limits.

The recording store remains shared input for future runs. It does not directly push captured traffic into workers. Later recording or endpoint regrouping cannot mutate an already sealed active corpus.

## Campaign command and preparation

```text
REST / MCP
    ↓
shared commands → durable Operation receipt → observers
    ↓
runtime-owned execution
    ↓
operations.Runner → engine → CampaignRun + sealed corpus
```

The application service accepts the command and hands execution to the runtime.
Preparation reserves resources, seals the input corpus, records its identity and
prepares mutation data and baseline controls before workers start. Optional LLM
planning runs during preparation. Stop records cancellation intent for a specific
run, and the runner subsequently finalizes that run.

See the [command contract](../contracts/api-engine.md#commands-and-observations)
for receipts, retries and status reads, and [run history](../domains/campaign-management.md#run-history-and-command-identity)
for the data retained after execution.

## Execution, detection and publication

The campaign task generator selects inputs and mutation seeds for a bounded worker pool. Workers mutate requests or sequences, replay them, evaluate anomalies, then confirm and minimize applicable findings. Cookies, variables and stateful bindings belong to private replay contexts. Triage uses a model-only isolated replay port; each isolated observation starts with fresh state.

Shared campaign traffic accounting covers preparation, candidate requests, live controls, confirmation, redirects and transport retries. Request admission belongs to network execution, not merely task generation. Baseline history does not replace fresh controls. Transport failure before transmission is not evidence that a target produced a timeout.

Finding publication coordinates SQL metadata and confined artifact files through recoverable publication states. Optional bounded batchers/pipelines drain before campaign finalization. Reproduction reads retained concrete evidence through the existing job workflow. Raw captures remain private evidence; normal MCP/report projections redact sensitive values and constrain artifact access.

## Observers and model work

REST and SSE share statistics snapshots through `CampaignStatistics`. MCP reads
fresh state through `CampaignStatus`. See the [observer contract](../contracts/api-engine.md#statistics-and-observers)
for cache bounds and invalidation. Frontend query cancellation propagates through
API wrappers to `fetch`.

LLM analysis and report jobs use application services, bounded task ownership, persisted progress and explicit cancellation/recovery. Model transport is configured independently of the finding workflow. HTTP campaigns can opt into Isolation Forest and prepared local embeddings. Offline ML jobs remain paused; historical records are retained.

## Startup, recovery and shutdown

The CLI constructs stores and services under a bounded startup context. Recovery errors prevent serving. Runtime ownership is checked before producers start and while they run; loss of PostgreSQL ownership initiates shutdown.

On shutdown, the runtime closes admission and cancels producers before draining
work and releasing storage. See [runtime ownership and shutdown](layers.md#composition-and-lifetime)
for the order and deadlines.

Recovery preserves interrupted/uncertain work rather than blindly retrying external side effects. Completed artifact publication and retained operation records are reconciled through their own recovery contracts.

## Related contracts

- [`layers.md`](layers.md) — dependency directions and runtime guarantees
- [`security-model.md`](security-model.md) — access, TLS and data boundaries
- [`../contracts/api-engine.md`](../contracts/api-engine.md) — commands, observations and statistics
- [`../contracts/engine-replayer.md`](../contracts/engine-replayer.md) — isolated replay and shared result types
- [`../contracts/proxy-recorder.md`](../contracts/proxy-recorder.md) — recording acknowledgement and concurrency

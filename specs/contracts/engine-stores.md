# Engine → Stores

Consumer-owned ports live in `internal/engine`; `internal/db` implements them.
CLI injects the same concrete stores into engine and application services.
Workers, reproduction and grouping receive only the capabilities they use.

`db.FindingStore` keeps its row mapping in `findings.go`, read queries in
`findings_read.go`, publication and direct updates in `findings_write.go`, and
manual reproduction persistence in `findings_reproduction.go`. These files share
the same store and transaction boundaries.

## Campaign persistence

`CampaignStore` composes `RunStore`, optimistic `UpdateStatus`, execution/traffic
snapshots, additive test statistics and lifecycle recovery reads. `RunStore`
freezes run identity/configuration and prepares/finalizes the accepted execution.
Failed persistence must not be reported as a successful terminal run.

`CaseStatisticsWriter.IncrementTests` accounts for completed tests. Finding
counts belong to the publication transaction described below; workers must not
add them again.

Campaign test totals accumulate across runs: `campaigns.tests_done` and the
`run_tests_start` snapshot use BIGINT, with `int64` lifetime read models. Starting
a run captures that total without resetting it; the history projection adds only
each increment to the active run. Run counters retain their existing INTEGER
storage. Statistics subtract the snapshot before converting the current-run
delta to a floating-point rate. Public counter fields remain JSON numbers.
Migration 047 preserves totals and quota accounting; its downgrade rejects
out-of-range totals rather than truncating history.

Retained inputs and exchange batches use COPY into transaction-local staging.
Cancellation must roll back publication and quota accounting and release the
connection. The pinned [driver patch](../../third_party/PQ-PATCH.md) discards an
active COPY connection before rollback can compete with its response reader.
Successful COPY and ordinary transaction handling keep their existing paths.

## Finding publication

`CaseFindingStore` combines the publication and finding-index ports:

```go
GetByID(context.Context, string) (*model.Finding, error)
CreateWithArtifact(context.Context, model.Finding, model.Artifact) error
ExistsBySignature(context.Context, string, string) (bool, error)
ObserveRunFinding(context.Context, string, string, string) error
```

`CreateWithArtifact` commits a new finding, its PENDING artifact receipt and the
campaign finding increment in one transaction. The active `CampaignRun` counter
is projected in that same transaction. Batched publication has the same contract,
counts only newly inserted identities and isolates duplicate signatures.
Bare `db.FindingStore.Create` supports finding-only callers and fixtures and does not
perform this publication accounting.

Signature locking and a second existence check protect concurrent publication.
`ErrDuplicateFinding` acknowledges an existing signature, not another counter
increment. A failure before COMMIT carries `ErrFindingRejected`; a failed COMMIT
acknowledgement remains uncertain. Reconcile the frozen finding identity before
publishing its retained evidence. Never rerun target traffic to recover a local
persistence acknowledgement.

Artifact file publication then records READY/FAILED through
`artifactMetadataWriter.SetPublication`. File publication and its terminal receipt
retain separate ownership and retry rules.

## Reproduction

`ReproductionStore` exposes `GetByID`, `ClaimReproduction` and
`CompleteReproduction`. Claim atomically owns an attempt; completion persists the
frozen verdict for that attempt. A pending terminal receipt blocks a new claim by
that worker. Reproduction neither publishes new findings nor groups them.

Autopilot uses a separate `autopilot/contract.AttemptStore` journal.
Its reservations never set legacy `findings.reproduce_status=ENQUEUED` and
cannot be claimed by this worker. Manual enqueue serializes with task journal
admission and rejects `reserved`/`running`/`unknown` owned slots. The journal
does not execute task HTTP. CLI supplies the guarded task executor separately
through `AttemptHost`; see the [replay contract](engine-replayer.md).

`ArtifactStore` supplies the verified evidence metadata for replay in addition to
its artifact publication capability. Reading evidence does not imply changing the
original finding's triage state.

## Grouping

`PendingGroupingStore` exposes only:

```go
ListUngroupedConfirmed(context.Context, string, int) ([]model.Finding, error)
UpdateFindingGroups(context.Context, map[string]string) error
```

Final grouping and the periodic CLI loop both use `GroupPendingFindings`, which
reads at most 500 pending rows and writes assignments in one bounded batch.
Final grouping continues while a full batch was returned and its context remains
active. Periodic grouping processes one batch per tick. No fallback loads the
first 10,000 confirmed findings or silently skips a production store capability.

The engine's orchestration-level `FindingStore` composes `CaseFindingStore`,
`PendingGroupingStore` and `ReproductionStore`; it is not passed whole to workers.

## Related contracts

- [`api-engine.md`](api-engine.md): command acceptance and observations.
- [`engine-replayer.md`](engine-replayer.md): replay and traffic controls.
- [`../domains/fuzzing-engine/engine.md`](../domains/fuzzing-engine/engine.md): execution stages.

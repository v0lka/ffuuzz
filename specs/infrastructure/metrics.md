# Prometheus metrics

## Ownership and exposure

`internal/metrics` owns Prometheus collectors; CLI constructs one runtime gatherer
with `RegistryWithCorpus(recordingStore, database)`. REST exposes it at `/metrics`
through the existing access policy. Shared process event counters use a custom
registry; corpus and infrastructure snapshots belong to their runtime.

## Corpus availability

`ffuuzz_corpus_size` is the committed recording count. A successful empty corpus
publishes size `0` and `ffuuzz_corpus_collection_success 1`. An unavailable count
publishes only `ffuuzz_corpus_collection_success 0`; no false zero or stale count
is emitted. Independent metrics remain available. The strict HTTP handler still
rejects unrelated registry/encoding failures. Count reads retain a two-second
budget, one-second success/failure cache and coalescing of concurrent scrapes.

Changing source availability does not change the meaning of Prometheus `up`:
`up=1` means a valid exposition was served, not that every data source is healthy.
Deploy the source-availability alerts in
[`docs/examples/prometheus-alerts.yml`](../../docs/examples/prometheus-alerts.yml).
SQL error strings, DSNs and local paths never enter metric values or labels.

## Infrastructure snapshots

`db.Database.PoolStats` reads local `sql.DB.Stats` without borrowing a connection
or probing replica readiness. Fixed `pool` labels are `data`, `control`, `replica`;
unconfigured pools are omitted. Exported metrics are:

- `ffuuzz_db_pool_in_use`, `ffuuzz_db_pool_max_open` (gauges).
- `ffuuzz_db_pool_wait_count_total`, `ffuuzz_db_pool_wait_seconds_total` (counters).

Interpret saturation together with growth of waits. Cumulative wait time is
seconds, not the latest query latency. Only counters from the same pool lifetime
are comparable.

The existing single-statement `StorageUsage` read supplies used/max rows and
logical bytes for `data` and `control_operations`, and rows only for
`run_controls`. Families are `ffuuzz_storage_rows`, `ffuuzz_storage_max_rows`,
`ffuuzz_storage_logical_bytes`, `ffuuzz_storage_max_logical_bytes`, labelled by
fixed `budget` values. Run controls have no byte budget; no zero byte capacity
is invented. These are logical accounting values, not physical disk usage.

Quota snapshots have the same two-second read budget and one-second coalesced
cache. Failure publishes `ffuuzz_storage_collection_success 0` and omits quota
samples while keeping local pool statistics and independent counters. This first
set does not claim coverage of every per-task/inference/control budget or queue.

## Existing event metrics

The process registry retains tests/findings counters with bounded method/endpoint
labels, upstream request duration histogram, acknowledged capture attempts and
results, certificate cache hits/misses/evictions, certificate/CONNECT errors and
endpoint collapses/merges. Existing category and cardinality bounds remain.

No scrape executes commands, flushes queues, performs cleanup, starts work or
modifies quota state. No new registry manager or background polling loop is used.

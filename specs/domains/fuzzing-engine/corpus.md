# Corpus

## Responsibility

`corpus.Manager` loads the accepted recording selection into a sealed source.
The compact index supports planning; workers borrow original payloads only while
executing a case. Recorded response statuses are advisory metadata. Comparative
detectors collect fresh controls and do not treat captured latency as a live
baseline.

## Input and storage contracts

`NewManager(recordings RecordingReader, logger zerolog.Logger)` receives a
recording reader, not a campaign store. `OpenSource(ctx, recordingIDs, observe)`
uses the immutable selection supplied by the accepted run. Production storage
streams a consistent corpus into `Snapshot`; the basic reader adapter remains
available to small in-memory callers and fixtures.

The manager applies recording purpose before adding seeds: independent exchanges
become independent seeds; explicitly classified scenarios retain their order.
Ambiguous legacy recordings require an explicit classification before execution.
The observer extracts mutation planning inputs while original payloads are read.

A `Source` provides `Index`, `Borrow`, `Stats`, `Digest` and `Close`. `Snapshot`
keeps private serialized inputs, a compact planning index and a bounded payload
cache with shared leases. Logical snapshot/cache byte limits do not represent the
whole Go heap. The Unix temporary file is unlinked while its descriptor remains
owned by the source. Closing the source releases its file and cache.

`CorpusStats.sessions/exchanges` count the sealed input corpus, not generated or
sent requests. Those counts remain part of the frozen execution statistics.
Current editable recording metadata is exposed separately as
`CampaignStats.recording_selection`.

## Recorded response metadata

```go
func RecordedStatuses(sessions []model.RecordingSession) map[string]int
```

The pure helper iterates each exchange and keys its status by that exchange's
method and normalized request path. Session target metadata does not replace an
individual request path. If the same endpoint appears more than once, the last
recorded status wins, preserving the previous advisory status policy.

Only status metadata is prepared here. Fresh response bodies, shape statistics
and latency controls belong to the detector/control path. Persisted baseline
history retains its separate identity, expiry and privacy rules.

## Execution flow

```text
accepted run recording IDs
  → OpenSource and planning observer
  → sealed source + compact index
  → RecordedStatuses + endpoint planner + prepared mutation pipeline
  → preparedRun transferred directly to execution
  → workers borrow/release payloads
  → final statistics freeze and source close
```

Preparation failures close the source before execution starts. Empty selections
or invalid recording purpose fail preparation without target traffic. Optional
retained run inputs use their own persistence and retention policy; a temporary
source alone does not promise replay after process exit.

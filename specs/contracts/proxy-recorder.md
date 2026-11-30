# Proxy → Recorder

## Overview

The MITM proxy records intercepted HTTP exchanges through the `Recorder` interface. The proxy depends on the interface (defined in `internal/recorder`); the `DBRecorder` concrete implementation is injected at startup.

## Interfaces

```go
// internal/recorder/recorder.go

type Recorder interface {
    Record(tx *TxRecord) error
    Close() error
}

type TxRecord struct {
    RequestID   string
    Time        time.Time
    Method      string
    URL         string
    ReqHeaders  map[string][]string
    ReqBody     string              // Base64-encoded
    ReqTrunc    bool
    RespStatus  int
    RespHeaders map[string][]string
    RespBody    string              // Base64-encoded
    RespTrunc   bool
    Timings     map[string]int64
}
```

Upstream failures retain the captured request with `RespStatus = 0` and `RespTrunc = true`; the proxy-generated 502 is not represented as a target response. Requests rejected before forwarding are not recorded.

## Implementations

| Type | Package | Notes |
|------|---------|-------|
| `DBRecorder` | `internal/recorder` | Stores independent HTTP exchanges by origin and normalized endpoint in PostgreSQL |
| `jsonl` | `internal/recorder` | Writes JSONL to a file (standalone `proxy` command) |

The `DBRecorder` wraps a `RecordingInserter` interface for the actual DB write:

```go
type RecordingInserter interface {
    FindOrAppend(ctx context.Context, sess model.RecordingSession) (string, bool, error)
}
```

`db.RecordingStore` implements `RecordingInserter` via its `FindOrAppend` method.

`DBRecorder` admits at most eight concurrent synchronous writes. Admission and SQL share a five-second deadline; a write is acknowledged only after the store returns. The recorder does not hold a global mutex during SQL and does not acknowledge work merely because it entered a background queue. `RecordingInserter.FindOrAppend` must atomically append and remain safe for concurrent calls. JSONL recording keeps its own file-write lock.

`db.RecordingStore.FindOrAppend` uses one transaction with the storage-budget
lock and a locked lookup of the appendable endpoint group. The returned string
is the recording ID, and the boolean indicates whether a group was created.
The store appends an exchange even when another exchange has the same request ID.

## Initialization

In `internal/cli/runtime_execution.go`:

```go
rec := recorder.NewDBRecorder(recordingStore, resolver, logger)

proxy := mitm.New(mitm.Config{
    Recorder: rec,  // recorder.Recorder interface
    // ...
})
```

## Data Flow

```
MITM Proxy.ServeHTTP() handles a request:
    │
    ├── Forward request to origin
    ├── Stream the response while capturing bounded request and response bodies
    │
    ├── Build TxRecord:
    │   ├── RequestID, Time, Method, URL
    │   ├── ReqHeaders (after RemoveHopByHop)
    │   ├── ReqBody (Base64 from the streamed upload capture)
    │   ├── ReqTrunc (true if body > MaxBodyBytes)
    │   ├── RespStatus, RespHeaders
    │   ├── RespBody (Base64 from the bounded response capture)
    │   ├── RespTrunc
    │   └── Timings (duration_ms, etc.)
    │
    └── cfg.Recorder.Record(tx)
        │
        ├── DBRecorder:
        │   ├── Parse URL → scheme, host, port, path, query
        │   ├── endpoint.NormalizePath(path)
        │   ├── TxRecordToExchange(*tx) → Exchange in an independent RecordingSession
        │   ├── resolver.RecordPath(ctx, origin, normalizedPath, persist), if configured
        │   │   └── FindOrAppend(ctx, session) → recordings + exchanges
        │   └── Reconcile the catalogue after the write is acknowledged
        │
        └── jsonl (standalone proxy):
            └── Write JSON line to file
```

## Breaking Change Checklist

Manual browser capture reuses TxRecord-to-Exchange conversion through a private
CLI recorder adapter. Each independent recording and its durable session link
commit atomically; it does not use the endpoint-appending DBRecorder or a crawl
prefix. Its lifecycle owner drains the proxy and bounded writers before SQL.
See [manual capture](../domains/manual-browser-capture.md).

- [ ] Is the `TxRecord` struct format changing? → update both `DBRecorder` and `jsonl`, and `TxRecordToExchange`
- [ ] Is the `Recorder` interface signature changing? → update all implementations and the MITM proxy
- [ ] Is `RecordingInserter` interface changing? → update `db.RecordingStore.FindOrAppend`
- [ ] Are new fields added to `TxRecord`? → ensure they are populated in the MITM proxy before `Record()` is called
- [ ] Is the recording path normalisation logic changing? → verify `endpoint.NormalizePath` and `Resolver.RecordPath` compatibility

## Related

- [`domains/traffic-capture/mitm.md`](../domains/traffic-capture/mitm.md) — MITM proxy details
- [`domains/traffic-capture/recorder.md`](../domains/traffic-capture/recorder.md) — recorder details
- [`cli-infrastructure.md`](cli-infrastructure.md) — how these are wired at startup

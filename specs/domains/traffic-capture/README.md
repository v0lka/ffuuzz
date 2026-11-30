# Traffic Capture

## Overview

The traffic capture domain intercepts real HTTP/HTTPS traffic, records it to PostgreSQL, and normalizes endpoint path patterns. It is the "record" phase of FFUUZZ's record-then-fuzz workflow. Components: MITM proxy (intercepts), Recorder (persists with path normalization), Endpoint Resolver (detects parameterized path patterns and triggers DB merges).

## Key Files

| File | Role |
|------|------|
| `internal/mitm/mitm.go` | MITM proxy: CONNECT tunneling, TLS interception, recording |
| `internal/recorder/recorder.go` | `Recorder` interface, `TxRecord`, `DBRecorder` |
| `internal/endpoint/resolver.go` | `Resolver`: path trie, collapse detection, `Merger` interface |
| `internal/endpoint/normalize.go` | `NormalizePath()` heuristic path normalisation |
| `internal/endpoint/trie.go` | `trieNode` segment trie with cardinality tracking |

## Core Types

```go
// Recorder captures HTTP exchanges to storage.
type Recorder interface {
    Record(tx *TxRecord) error
    Close() error
}

// Origin identifies a target by scheme, host, and port.
type Origin struct {
    Scheme string
    Host   string
    Port   int
}
```

## Flow

```
┌──────────────────┐     ┌────────────────┐     ┌───────────────────┐
│   MITM Proxy     │────►│   Recorder     │────►│  Endpoint Resolver │
│ (127.0.0.1:8080) │     │  (DBRecorder)  │     │  (Trie + Merger)  │
│                  │     │                │     │                   │
│ HTTP:            │     │ 1. Parse URL   │     │ 1. RecordPath()   │
│  stream → record │     │ 2. Normalize   │     │ 2. Persist first  │
│                  │     │    path        │     │ 3. Observe path   │
│                  │     │ 3. Convert     │     │ 4. Collapse if    │
│ HTTPS:           │     │    TxRecord    │     │    threshold met  │
│  CONNECT → TLS   │     │    → Exchange  │     │ 5. DB merge via   │
│  → tunnel →      │     │ 4. FindOrAppend│     │    Merger interface│
│  record          │     │    in DB       │     │                   │
└──────────────────┘     └────────────────┘     └───────────────────┘
```

The MITM proxy calls `Recorder.Record()` for each captured HTTP exchange. `DBRecorder` normalises the catalogue path and uses `Resolver.RecordPath` to coordinate the SQL write with any later statistical collapse.

## Components

- [`mitm.md`](mitm.md) — MITM proxy: HTTP handling, CONNECT hijacking, TLS interception
- [`recorder.md`](recorder.md) — Recorder interface, DBRecorder, JSONL file recorder
- [`endpoint.md`](endpoint.md) — Path normalisation, segment trie, collapse detection

## Invariants

- Each HTTP handler invokes recording synchronously after streaming its response. Other handlers can run concurrently.
- The `Resolver` operates per-origin. A trie tracks paths for `https://api.example.com:443` independently from `https://api.example.com:8443`.
- `NormalizePath()` uses local heuristics to replace recognized dynamic segments with `{_}`.
- Live endpoint collapse queues a bounded asynchronous database merge after capture is acknowledged. The resolver owns retries.
- Startup rebuild reads bounded catalogue pages. A partial rebuild retains the sample and skips startup merges.

## Configuration

| Config field | Type | Default | Effect |
|---|---|---|---|
| `Config.ProxyAddress` | string | `127.0.0.1:8080` | MITM proxy listen address |
| `Config.MaxBodyBytes` | int | 65536 | Maximum request/response body size to record |
| `Config.TLSSkipVerify` | bool | false | Explicitly skip TLS verification for upstream connections |

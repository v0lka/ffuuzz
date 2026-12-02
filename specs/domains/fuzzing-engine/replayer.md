# Replayer

## Responsibility

Sends HTTP exchanges to the selected target and collects bounded responses. `WorkerContext` owns cookies, manually extracted variables and stateful bindings. The engine and triage use `ReplayIsolatedSession`, which creates fresh state for each observation; steps within that observation share it.

## Key Types

- `Replayer` is the HTTP adapter. It retains the configured client/transport, traffic policy, request limits and shared `ResponseBudget`.
- `model.ExchangeResult` contains the original exchange, `RequestBeforeReplay`, status, headers, body, `BodyTruncated`, request provenance and any exchange error. `Release()` ends its retained-response lease; copied results share an idempotent release.
- `WorkerContext` contains a private cookie jar, HTTP client, `map[string]string` variables and session-scoped stateful bindings. It is not goroutine-safe.
- `model.ResponseExtractionRule` identifies a variable name, body/header source, optional header name and regex with a capture group. The original serialized shape is retained for saved baseline compatibility.

## Public API

```go
New(client *http.Client, logger zerolog.Logger) *Replayer
ReplayExchange(ctx context.Context, ex model.Exchange, baseURL string,
    wctx *WorkerContext) ExchangeResult
ReplaySession(ctx context.Context, session model.RecordingSession, baseURL string,
    wctx *WorkerContext, rules []ExtractionRule) ([]ExchangeResult, error)
ReplayIsolatedSession(ctx context.Context, session model.RecordingSession,
    baseURL string, budget time.Duration,
    rules []model.ResponseExtractionRule) ([]model.ExchangeResult, error)
```

`New(nil, ...)` selects the default client. `ReplayExchange` applies substitutions and stateful bindings, sends one exchange, and records transport/body failures in its result. `ReplaySession` prepares extraction rules before any traffic and replays steps sequentially. Invalid rules, session cancellation and extraction-memory exhaustion are session errors; a failed exchange remains available in the result list. Callers release returned results after detection, confirmation or publication.

`ReplayIsolatedSession` copies the configured client policy, gives it a fresh cookie jar and the requested timeout, then calls `ReplaySession`. Direct `ReplaySession` callers own their context lifetime and may deliberately preserve values between calls.

## Variables and extraction

Templates use `{{name}}` in paths, query strings, headers and decoded bodies. Values are inserted once; placeholders inside a value are not recursively expanded. Expansion is subject to the resolved request limits. Unknown literal placeholders retain the existing behavior of remaining unchanged.

At most 64 configured extraction rules are compiled once per replay. A rule's first capture becomes its value. No match preserves the previous value; an unmatched optional capture stores an explicit empty string, matching Go regexp semantics. Standalone `ExtractVariables` skips invalid rules and returns resource errors.

Body matching searches the byte buffer directly. Only the selected capture is copied into its owned string; header captures are cloned as well. A short value cannot retain the entire response. Total variable-value lengths in a context are limited to the existing `MaxSessionResponseMemory` (32 MiB). Replacement subtracts the old value's length. Exhaustion returns `ErrResponseMemory` before another value is stored and stops the session before another request. This value limit is separate from the shared raw-response buffer budget.

### Incomplete responses

Body rules never extract from a truncated body. Header rules may still use received headers. Previously valid values survive an incomplete or unrelated response. If a missing body variable became unavailable because of an incomplete response, a later request depending on it fails before transmission. Independent steps may proceed; a later complete capture makes that variable available again. Ordinary unknown literal placeholders are unaffected.

A transport/body error ends the session's exchange loop. Stateful producer capture also rejects incomplete responses. A known exploration prefix additionally checks its expected produced values before continuing.

## Memory and timing

- A response body is captured up to 8 MiB. An oversized successful response has `BodyTruncated=true`; truncation alone is not a transport error.
- One session retains at most 32 MiB of response body capacity plus owned header strings and conservative map/value-container charges. Header storage is reserved before copying; refusal returns `ErrResponseMemory` with no partial header map.
- Campaigns and reproduction share a runtime-owned `ResponseBudget`, 256 MiB by default. A single result lease covers headers and body; buffer growth additionally accounts for temporarily overlapping allocations. `Release()` clears both fields without mutating maps shared by result copies. These are retained-storage charges, not an exact process heap/RSS limit.
- The standard replay transport explicitly retains Go's 10 MiB response-header parsing ceiling. Go's HTTP/2 conversion adds 320 bytes to a positive HTTP/1 setting; this does not reject previously accepted responses. Injected transport limits remain unchanged. Framing probes retain their separate 64 KiB cumulative header ceiling.
- Recognized local header/trailer parsing limits carry `model.ErrResponseHeadersTooLarge` while preserving the original transport error. Controlled comparisons treat capture exhaustion in any preparation or target response as `comparison_limit`, never a negative target observation. Formal comparisons also bound retained headers and body capacity together to 32 MiB.
- HTTP/2's encoded-header and HPACK string guards can erase size-limit detail into connection `PROTOCOL_ERROR`/`COMPRESSION_ERROR`. Such indistinguishable parsing failures carry `model.ErrResponseCaptureIncomplete` and remain `incomplete`/inconclusive rather than being labelled a proven header limit or a negative criterion observation.
- Variable strings own their captures and have the separate 32 MiB per-context value limit described above.
- Queue waits for traffic admission/pacing are excluded from the active HTTP timeout and reported target latency. Caller deadlines continue to run.
- The network slot remains held through response-body processing. Redirects and retries consume their own jointly admitted pacing permits.

## Target Scope

The base URL is parsed independently from recording data. After substitution, the request must retain its scheme, hostname, effective port and configured userinfo. A path such as `@other-host/path` cannot change the selected origin: replay returns `ErrTargetScope`, `PhaseBeforeRequest` and `RequestSent=false` without contacting either server.

Wire paths, percent escapes, repeated slashes, queries and base path prefixes are preserved. Redirects remain within the selected HTTP(S) origin; stricter configured redirect callbacks cannot be widened.

## Invariants

- Isolated observations do not share cookies or variables. Steps within a session share their context.
- `model.CloneExchange` owns mutable request/response fields, including optional scalar schema bounds; the pre-substitution request snapshot uses that same clone.
- Malformed extraction rules fail before target traffic.
- Truncated bodies cannot generate fresh manual variables or complete stateful producer evidence.
- A missing variable attributed to an incomplete body prevents dependent traffic without blocking independent steps.
- Missing captures do not clear unrelated or previously valid values.
- Extracted values and raw response buffers each have explicit bounds and different lifetimes.
- Consumers release response leases only after finishing with the returned bytes.

## Related

- [`engine-replayer.md`](../../contracts/engine-replayer.md) — engine and triage replay port.
- [`security-model.md`](../../architecture/security-model.md) — scope, request expansion and private evidence.

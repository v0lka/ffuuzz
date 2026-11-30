# Anomaly detection

HTTP detectors evaluate individual replay exchanges and return candidate findings. The engine supplies replay provenance and, for comparative checks, fresh observations of the original request with the same preparation prefix. Triage confirms eligible candidates separately.

## HTTP detectors

[`NewMultiDetector`](../../internal/anomaly/detector.go) always registers the timeout detector. Campaign settings in `model.AnomalyConfig` enable the other checks.

| Detector | Setting | Candidate evidence |
|---|---|---|
| Timeout | Always enabled | A sent request timed out while waiting for response headers or body. Cancellation and pre-send failures are excluded. |
| Server error | `Detect5xx` | A complete 5xx response. The recorded status is advisory. |
| Latency | `LatencyMultiplier` greater than 1 | A complete response exceeds the baseline multiplier, minimum latency and minimum delta thresholds. |
| Regex | `RegexPatterns` | A nonempty pattern match in a complete response body, absent from any available fresh controls. |
| Status code change | `DetectStatusCodeChanges` | The candidate changes the stable status observed in controls. |
| Response size | `DetectResponseSize` | The candidate body size differs sufficiently from the controls. |
| Header change | `DetectHeaderChanges` | A selected response header changes relative to controls. |
| Response diff | `DetectDiff` | A supported response comparison finds a material difference from controls. |
| Connection reset | `DetectConnectionResets` | A sent request encounters a connection reset in a supported phase. |
| Open redirect | `DetectRedirects` | The candidate redirects to a different origin supplied by changed input and absent from the controls. |
| Reflection | `DetectReflections` | Mutated input appears in the candidate response under the reflection rule. |

## Evidence boundaries

- Detectors consume `model.ExchangeResult` and return `AnomalyHit` values. The engine attaches the affected exchange, mutation context and control session.
- A complete response has a valid HTTP status, a sent request, a captured body within limits and no replay or context error. Individual rules check the evidence they require. For example, regex skips truncated bodies, and several comparison rules require at least three usable controls.
- A saved recording supplies inputs and historical metadata. `LiveBaseline` uses fresh, complete controls on the current target. The server-error detector can flag a 5xx even when the recording had a 5xx. Controlled confirmation decides whether the mutation introduced it.
- Campaign validation rejects invalid regex patterns. Detector construction compiles the patterns once per detector instance.
- Isolation Forest, embeddings and gRPC comparisons have separate execution paths. A detector hit is distinct from a confirmed finding.

## Related

- [Controlled confirmation and minimization](triage.md)
- [Formal response detectors](../../internal/anomaly/formal.go), [response diff](../../internal/anomaly/diff.go) and [transport and input detectors](../../internal/anomaly/transport_input.go)
- [Replay and result ownership](../contracts/engine-replayer.md)

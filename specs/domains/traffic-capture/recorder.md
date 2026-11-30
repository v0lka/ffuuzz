# Recorder

## Responsibility

The recorder stores intercepted HTTP exchanges as inputs for later fuzzing.
The main proxy uses `DBRecorder` to keep independent examples in PostgreSQL.
The standalone `ffuuzz proxy` writes one transaction per JSONL line without
endpoint grouping. The [Proxy–Recorder contract](../../contracts/proxy-recorder.md)
defines both interfaces, the write sequence, and the acknowledgement rules.

## Catalogue path and replay path

The catalogue groups exchanges by scheme, host, port and normalized path.
For example, requests to `/users/123` and `/users/456` can share the catalogue
entry `/users/{_}`. Campaigns use each of those exchanges as an independent
example.

Each exchange keeps its original escaped request path and query for replay.
An encoded slash such as `%2F` can affect server routing, so normalization
applies to the catalogue field alone. The resolver can regroup catalogue entries
after a successful capture while preserving the requests that were recorded.
See [endpoint resolution](endpoint.md).

## Capture outcomes

`ffuuzz_corpus_size` counts retained recordings from storage. The capture
metrics count attempts and outcomes, so several successful exchanges can
increase the capture counters while leaving the number of catalogue entries
unchanged. If parsing or persistence fails, the recorder returns an error and
the proxy logs it. See [capture metrics](../../infrastructure/metrics.md).

## Conversion

[`TxRecordToExchange` and `ExchangeToTxRecord`](../../../internal/recorder/recorder.go)
convert between the JSONL transaction format and the domain exchange.
The REST [recordings export](../recordings.md#import-and-export-boundaries)
uses a sessions envelope.

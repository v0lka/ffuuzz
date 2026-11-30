# Recorded traffic summary

The `ffuuzz record` command streams JSONL transactions and accumulates totals with [`report.Summary.Add`](../../internal/report/report.go). `BuildSummary` exposes the same aggregation for a slice.

- `total` counts each transaction.
- `by_method` and `by_status` count exact methods and HTTP status codes.
- `by_host` uses the parsed URL host, including an explicit port when present. For example, `https://api.example.com:443/path` contributes to `api.example.com:443`. Invalid URLs and URLs without a host still count in the other totals.
- An empty input yields empty maps.

See the [user guide](../../docs/user-guide.md#cli-and-api-reference) for the command invocation.

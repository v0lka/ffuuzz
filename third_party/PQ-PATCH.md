# PostgreSQL driver connection, cancellation and COPY patch

FFUUZZ uses the production packages of `github.com/lib/pq` v1.12.3 through
`go.mod` replacement `./third_party/pq`. The original LICENSE and module file
are retained. Upstream tests, fixtures, generators and private test helpers are
omitted; local `TestFFUUZZ*` regressions and the other supported-platform and
public compatibility packages are included.

Upstream source: <https://github.com/lib/pq/tree/v1.12.3>.
Original module checksum: `h1:tTWxr2YLKwIvK90ZXEw8GP7UFHtcbTtty8zsI+YjrfQ=`.
Original go.mod checksum: `h1:/p+8NSbOcwzAEI7wiMXFlgydTwcgTr3OSKMsD2BitpA=`.

The registered driver passes the pool's context to each new connection. The
earlier of the caller deadline and the configured per-attempt timeout bounds
dial, TLS, authentication and target-session checks. A failed attempt closes its
socket before a fallback. A successful attempt joins the cancellation watcher
before handing its socket to the pool.

Context cancellation first marks the connection unusable and closes its original
physical socket, including when protocol I/O is wrapped in TLS. It does not send
Terminate through a blocked connection. A best-effort CancelRequest then signals
server work with a separate one-second budget covering dial, TLS, write and read.
Each lease joins its watcher before returning, so late cancellation
cannot interrupt the next successful lease. BEGIN is watched before its first
I/O; a successful BEGIN transfers that watcher to the transaction. Statements,
rows and individual COPY writes/flushes retain their appropriate watcher lifetime.
Canceled operations preserve their context error instead of returning ErrBadConn
and inviting an automatic retry; pool validation still discards the connection.
An unacknowledged COMMIT remains an unknown outcome, never evidence of rollback.
Losing the server response to possibly executed SQL also invalidates the socket.
The driver reports the uncertain result without ErrBadConn so database/sql
cannot replay an already applied write. A proven pre-execution failure can
still use the existing safe retry.

COPY has a separate atomic response-reader ownership marker. ReadyForQuery's
header clears the ordinary in-progress flag before its body/status is processed,
so that flag alone cannot safely authorize rollback SQL. While COPY owns its
reader, Rollback discards the physical socket instead of competing for responses.
The reader releases ownership only after its protocol/status work has finished,
then signals completion. Successful COPY, ordinary rollback and acknowledged
commits keep their existing protocol paths and connection reuse.

`pq-copy-cancel.patch` records the production-source diff; local regression tests
are retained separately in the snapshot. `pq.sha256` identifies every reviewed
file because Go does not verify a local replacement against the upstream module
checksum. Root buildinfo tests verify this manifest offline. Build identity
includes production sources and the module file; no build-time download or
patching is required.

Run the self-contained driver regressions explicitly: root `go test ./...` does
not traverse nested modules. CI uses `go test -race github.com/lib/pq -run
'^TestFFUUZZ'`. These tests use pipes and synthetic protocol peers, not user
PostgreSQL instances. Root database regressions additionally exercise real
PostgreSQL cancellation, active COPY rollback, pool replacement and exact retry.
No application publication, quota or operation-retry rules are changed here.

Before removing the replacement for an upstream release, verify both driver and
root database regressions. Updates must retain the license, record upstream
checksums, review the production diff and regenerate the complete manifest.

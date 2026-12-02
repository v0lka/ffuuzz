# Go MCP SDK patches

FFUUZZ uses the production packages of `github.com/modelcontextprotocol/go-sdk`
v1.8.0 through the local `go.mod` replacement `./third_party/go-sdk`.
The upstream copyright headers and LICENSE are retained unchanged. The
modified files identify each local modification. Tests, examples and documentation
generators are not copied; all source files of the retained production packages,
including client code and public auth extensions, are present.

Upstream source: <https://github.com/modelcontextprotocol/go-sdk/tree/v1.8.0>.
Original module checksum: `h1:KIvahhYqwtbeniWVPs3TcXEA7b8jEtwfBpOTAI+Urx4=`.
Original go.mod checksum: `h1:dL7u98E/zjJTGzEq+j30jQ8K2k1mb6LeAH4inEcSGts=`.

`go-sdk.patch` records every difference from the upstream production
files. The patch removes unknown method names and raw params from early protocol error
messages, including JSON-RPC method-not-found conversion and notification
diagnostics. Dispatch and transport behavior remain with the SDK. The exact
numeric-ID change is described below; the diagnostic patch preserves protocol
error codes. The invalid-params debug compatibility branch keeps its old code
behavior while using a fixed safe message.

Early version and header diagnostics also omit untrusted JSON-RPC versions,
MCP header/body values and initialization parameters, including IO/stdio errors
and logs. HTTP batching and stateful-rejection diagnostics retain their existing
status and debug compatibility behavior without reflecting the requested version.
Unsupported-version responses keep their code, supported-version list and data
shape, but use the fixed string `[redacted]` for `requested`. SDK negotiation uses
`supported`, so version selection and fallback remain unchanged. The special
initialization decoder retains its existing plain-error classification and
capability conversion; only its diagnostic text changes.

Numeric request IDs are decoded exactly only at the message envelope and the
cancellation preempter. Application parameters retain their original JSON types.
The existing numeric ID representation remains `int64`: integer-valued decimal
and exponent forms normalize to the same identity, while fractional or
out-of-range values receive a fixed error instead of truncation or overflow.
Request/response correlation, cancellation and batch duplicate checks therefore
share the same exact identity. String IDs and legacy null notifications retain
their existing behavior. No large-number runtime or new wire representation is
introduced.

A local replacement is not checked against the upstream module checksum by Go.
`go-sdk.sha256` records the exact copied and patched files; the root MCP tests
exercise the diagnostic and identifier boundaries through HTTP and IO/stdio
framing. Root buildinfo tests verify both local dependency manifests offline.
Build identity also includes the local SDK source and its nested module files.
No build-time download or patch application is required.

When an upstream release provides equivalent safe diagnostics and exact IDs,
run the root regression tests against it, then remove the replacement and this snapshot.
When updating the snapshot, review the upstream release, retain its license,
record the new module checksums and exact patch, and regenerate the manifest.
Do not replace this patch with another protocol parser or a chunk-output filter.

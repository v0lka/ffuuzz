# Security Model

## TLS interception

The MITM proxy terminates the client's TLS connection with a leaf certificate signed by the FFUUZZ CA. It opens a separate TLS connection to the origin. The test client must trust the public CA for interception to work.

### Root CA and Certificate Generation

[`store.CertStore`](../../internal/store/store.go) manages both the CA and the leaves.

- In disk mode, FFUUZZ creates an RSA-2048 root CA in the private `cert_dir` when both files are absent. It reuses a valid existing pair and refuses to replace an incomplete pair. The public certificate is `ca.pem`.
- In memory-only mode, each certificate store creates an ephemeral root and keeps its certificates in memory.
- A leaf is valid for at most one year and within the root's validity interval. Its subject alternative name is a DNS name or IP address according to the target. The LRU reuses current leaves. Concurrent misses for the same normalized host share a generation attempt.
- Trust the public CA only in the test client that needs interception. Keep the disk CA private key inside its protected certificate directory.

### TLS Config Hardening

Client-side interception defaults to TLS 1.2 as its minimum, with a 10-second handshake timeout. The store applies the configured minimum version and optional cipher and session ticket settings. Upstream verification is on by default. A testing environment with an untrusted certificate can use an appropriate trusted CA or an explicit verification override.

## Variable extraction safety

Configured rules extract the first regex capture from a response body or header. Replay validates and compiles the rules before sending traffic. Values belong to the private replay context and can be used by later steps in that session. Each isolated observation starts with fresh state. Truncated bodies cannot supply a fresh value, and a later request that depends on a value made unavailable by truncation fails before transmission.

See the [replay contract](../domains/fuzzing-engine/replayer.md#variables-and-extraction) for limits and incomplete-response behavior.

## Recorded data sensitivity

The recorder stores URLs, headers and body prefixes up to `MaxBodyBytes` (64 KiB by default). Base64 encodes body bytes. PostgreSQL recordings and local artifacts can contain credentials needed for replay. Treat these stores as private. Public evidence and report projections apply their own redaction and artifact access rules.

## Control-plane and persistence boundaries

The HTTP server is wrapped by `controlAccess` in `internal/api/access.go`. Protected routes are `/api`, `/api/*`, `/metrics` and `/healthz`; `/mcp` uses its independent access policy. Authentication and browser access checks are separate mechanisms:

- **Local mode without an API token**: `config.ValidateAPIAccess` allows only a `localhost` or literal loopback listener. Protected requests also require a loopback peer and must pass the Host/Origin checks. An arbitrary DNS name is not accepted as a local listener merely because it resolves to loopback.
- **API token configured**: protected requests require `Authorization: Bearer <token>`, including on a loopback listener. The configured token contains at least 32 bytes and no whitespace or control characters. Token comparison is constant-time.
- **Direct network mode**: a non-loopback listener requires an API token, and `config.LoadAPITLS` requires a control-server certificate/key pair before serving. This certificate is separate from the MITM CA. The network listener has no implicit browser origins; permitted origins are configured explicitly.
- **Host/Origin checks**: these restrict browser access and rebinding/cross-site requests; they do not authenticate a user. REST origin normalization and the configured allowlist do not replace Bearer authentication.
- **HTTP MCP**: the endpoint requires its own Bearer token of at least 32 bytes and checks any supplied Origin against its exact allowlist. REST credentials do not replace or bypass this boundary. Stdio MCP reserves stdout for the protocol.

Public errors do not expose SQL or internal file paths.

Artifact reads are confined to the selected directory. Publication is recoverable and stored payloads carry an explicit schema version. Runtime setting metadata masks database credentials and model keys.

Ownership loss closes admission and starts shutdown. The runtime keeps SQL pools
open through the manual browser capture join and the services' bounded final-write windows.
See [runtime ownership and shutdown](layers.md#composition-and-lifetime).

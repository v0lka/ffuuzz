# Manual test-browser capture

## Boundary and acceptance

`browsercapture.Service` owns one manual browser process, private temporary profile,
dedicated loopback MITM listener and accepted recording writes per runtime. CLI
composes its ports. Target pages receive no management token/native bridge.
Construction, availability, reads and recovery never launch a browser. There is
no CDP, automated clicking, CrawlJob or automatic ReplayScenario construction.

Implementation files share that same owner: `service.go` contains public session
methods, `capture_run.go` contains observation and state helpers,
`capture_policy.go` checks forwarded requests, `capture_recording.go` records
accepted traffic, and `capture_lifecycle.go` executes and settles the owned
process/profile. They use the same `Service`/`captureRun`, locks, cancellation
contexts and writer groups.

The target is macOS arm64 with an installed ordinary Google Chrome. The opt-in
`TestLivePackagedManualChrome` exercises the packaged backend and private
PostgreSQL. It checks HTTP wire paths and request bodies, real trusted HTTPS/leaf-SPKI,
upstream TLS rejection, scope/control-port blocking, streaming, bounded body
capture, owned-process/profile cleanup and durable identity/provenance after
restart. The test uses the signed-in macOS home for the login keychain, with
separate disposable desktop, database and Chrome profiles. An artificial home
can leave Chrome waiting for a missing keychain; the test must not reset it or
disable browser protections. Enterprise policy, other OS/browser versions and
other helper topologies remain separate acceptance gates. Fixture, fake-process
and SQL tests alone do not establish those gates.

The Traffic badge reads `GET /api/v1/traffic/activity`. The response carries live
collection IDs, kinds and phases. Browser captures that could not confirm their
final state or Chrome exit report `attention`; `saving` describes work still in progress.
The operation reads in-memory managers without launching Chrome, starting a
crawl or exposing target data.

## Launch and authorization

The launcher uses `browserinstall` to verify standard system/user Chrome bundles, canonical executable,
`com.google.Chrome`, Google's Developer ID signature, native Mach-O architecture,
version metadata and macOS minimum. Each launch rechecks the installation; nothing
is downloaded. Chrome receives an owned 0700 profile, one explicit proxy without
a DIRECT fallback entry, loopback bypass removal, QUIC/non-proxied WebRTC restrictions
and only retained leaf-SPKI exceptions. HTTP-only sessions add no certificate
exception. Browser protections remain; chromedp defaults, global certificate
bypasses and system CA/proxy changes are excluded. The allowlisted environment
omits application/DB/model credentials. Installation verification is shared with
the crawler; process and profile ownership remain separate. The crawler's explicit
`FFUUZZ_CHROME_PATH` override does not relax manual capture verification or its
macOS arm64 support boundary.

The target grants its exact effective scheme/host/port. At most sixteen auxiliary
origins are explicit; normalization is idempotent including the target. Origins
grant all paths. There are no wildcards, implicit subdomains, scheme/port expansion
or automatic redirect approval. Changes require a new session. Requests and
CONNECT are checked before forwarding. Resolved socket destinations cannot reach
local FFUUZZ control/proxy ports, including DNS aliases. Last blocked origin is
bounded scheme/host/port only, without path/query/user information.

The neutral MITM permission hook does not activate crawler response limits.
Manual capture forwards full responses and flushes streams while retaining at
most 64 KiB per body. A session admits at most 10,000 requests, lasts at most one
hour and has eight concurrent bounded SQL writes. Existing proxy connection
admission remains bounded. Client I/O/forwarding timeouts match the session bound.
Upstream TLS verification is mandatory. WebSocket upgrades are explicitly refused;
there is no duplex relay. QUIC/WebRTC flags do not prove OS-level confinement.

## Identity, storage and quota

The client supplies a UUID before Start. Identical normalized input reuses that
identity; different input conflicts. A stored session never launches again,
including after restart or uncertain acceptance. Observation cancellation does
not cancel accepted work. Stop names the immutable identity; stale Stop cannot
affect a newer session. Closing the last window is not assumed to end Chrome.
While Start admission is pending, a session read uses durable storage rather than
the in-memory reservation. Stop cancels browser preparation immediately and waits
for pending admission to settle before acknowledging the session. A Stop with
`BROWSER_CAPTURE_NOT_FOUND` leaves an unconfirmed Start available for explicit retry
with its original UUID and input, including after an earlier unconfirmed Stop.
An accepted local receipt can be forgotten explicitly after the server confirms
that its session is missing. Forgetting changes only this tab's ownership marker.

Each exchange becomes a separate independent/source=proxy/nonappendable recording.
`BrowserCaptureStore.Append` inserts it and its membership atomically through the
existing recording insertion. Endpoint normalization and FindOrAppend do not
participate. Stable capture IDs permit retry after lost ACK. Deleting a recording
leaves a membership tombstone; retry cannot resurrect it. Paginated membership
survives restart without becoming a click log or ordered replay scenario.

Migration 050 prepays immutable config plus 4608 bytes per session in the existing
independent control budget. Progress is bounded to 4096 bytes; updates consume no
additional quota and take no evidence-budget lock. AFTER INSERT/DELETE charges
only actual rows, including ON CONFLICT retries; UPDATE separately enforces identity
immutability. Membership uses the evidence budget; an exhausted budget rolls back
recording and membership together. Existing storage introspection includes both
lanes and reconciliation includes the prepaid reserve.

## Lifecycle and completeness

Migration 051 reserves the proxy port durably before serving or launching Chrome.
An unconfirmed process exit quarantines that port across restart, even when old
and new sessions retain the same target leaf key. New binds skip quarantined
ports; reservation errors never fall back to an untracked listener. Claims are
immutable and occupy the existing prepaid control row. Legacy rows are marked
with unknown port (-1), distinct from new pre-launch rows (0); an unknown legacy
endpoint without confirmed exit blocks new manual binds in that profile. No
process inspection or signalling is added. This quarantine belongs to one
database/profile, not a global registry of independent FFUUZZ installations.

States: starting, running, stopping, flushing, completed, failed, interrupted.
Running means the owned process started and capture is active, not page readiness.
Nonzero process exit is retained as failure. Stop cancels preparation and terminates
only the original process handle. The profile is removed only after confirmed
process/private-group exit. Uncertain exit retains the profile and blocks another
local launch. No process is adopted or signalled by application name.

The proxy publishes accept-loop completion separately from handler drain. An
unexpected loop exit prevents launch or ends capture as failed/partial with
`PROXY_FAILED`, including a concurrent Stop or browser exit. Planned closure and
temporary accept errors are not failures; accepted writers still drain before
terminal settlement. Proxy exit never proves that Chrome has exited.

One cleanup owner joins proxy producers, accepted writers and bounded terminal
settlement. Runtime joins it before SQL even after an observer/shared deadline;
managed PostgreSQL remains after SQL. Lost metadata ACKs use bounded exact readback.
Unresolved persistence is exposed as finalization_pending. Restart marks active
rows interrupted, without reopening Chrome or cleaning unknown profiles.

Requests counts authorized requests before transport admission; attempted counts
capture callbacks. Durable membership is authoritative for saved. Failed/truncated
captures, blocked resources and admitted requests without captures mark partial.
A delivered response is not a storage ACK. Explicit Stop can interrupt requests;
completed does not promise every response finished before Stop.

## REST contract

Existing control authentication applies; no new MCP tool is installed.

| Method/path under /api/v1 | Result |
| --- | --- |
| GET /browser-capture/availability | 200 BrowserAvailability |
| POST /browser-capture/sessions | 202 BrowserCaptureSession; input BrowserCaptureConfig, 64 KiB |
| GET /browser-capture/sessions | 200 BrowserCaptureSessionsPage |
| GET /browser-capture/sessions/{id} | 200 BrowserCaptureSession |
| POST /browser-capture/sessions/{id}/stop | 202 current session, including retries |
| GET /browser-capture/sessions/{id}/recordings | 200 BrowserCaptureRecordingsPage |

Start input: `{id,target_url,allowed_origins}`. A failed launch remains a durable
accepted session (202 then failed), not permission to launch again on retry.
Invalid input is 400; a body above 64 KiB is 413 `BODY_TOO_LARGE`, and a body
read timeout is 408 `REQUEST_TIMEOUT`. Busy/conflicting identity is 409, a missing
session 404 and an absent capability 503. Availability: AVAILABLE, CHROME_NOT_FOUND, CHROME_INVALID,
CHROME_UNSUPPORTED. Launch failure: CHROME_LAUNCH_FAILED; nonzero exit:
CHROME_EXIT_FAILED. Diagnostics contain no raw process errors, paths or credentials.

Empty pages remain `{items:[],limit,offset,has_more}` with limit 1–50 and offset
0–1,000,000. Sessions expose created_at, started_at, updated_at, completed_at,
status/stats, partial/reason, last_blocked_reason/origin, process_exited,
profile_removed and finalization_pending. Recording summaries contain id,
nullable recording_id, created_at, method (64 characters), path (2048 characters), origin, response_status
and body_truncated, without bodies/headers/queries. Null recording_id is a tombstone.

Wire types: internal/model/browser_capture.go and the API route catalogue.
OpenAPI is generated from these. Frontend implementation/types are coordinated
separately; this spec does not claim the current packaged app contains the new UI.

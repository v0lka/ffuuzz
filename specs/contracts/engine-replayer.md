# Engine and triage → replay

The engine creates the configured HTTP replay adapter and passes one campaign traffic policy to every network path: candidates, live controls, confirmation, minimization, redirects and transport retries. Shared request admission belongs to `traffic`; `replayer` implements HTTP behavior.

Task-owned HTTP additionally carries a trusted `traffic.HTTPGuard` from the
application binding. Accepted operations and detached engine contexts preserve
it explicitly and join its cancellation. It validates the final substituted URL
and cookie-jar headers before every transport attempt/redirect, commits shared
global/task/campaign pacing and slots, then reserves durable budget. A changed
task lane generation requeues before reservation or denies dispatch afterwards.
Rate/concurrency updates ignore stale task revisions. Slots last through body
consumption; retry/redirect waits release prior leases. Task HTTP disables ambient
and injected proxy callbacks, while manual requests retain their existing policy.
Task-owned reproduction binds an exact trusted attempt claim to this same
guard. CLI installs the active Triage tools and guarded executor; see the
[active Triage contract](autopilot-roles.md#active-triage-role-tools-835). A trusted guard
refusal or cancellation (including a body read and hidden retry) is wrapped as
`traffic.HTTPGuardError`, preserving its cause through `errors.Is`, and returned
by `ReplaySession` before ordinary per-exchange failure handling. Actual target
connection failures/client timeouts keep their previous observation behavior.
Thus an unsent denied request cannot masquerade as a negative observation.
`Engine.RunPreparedReproduction` runs a caller-owned prepared
payload, using the existing evaluator without finding/artifact/campaign reads.
It requires complete task admission and shares process/task pacing and slots.
Private per-call guard callbacks retain the original denial through legacy
comparison cancellation paths. Prepared calls join Engine.StopAll cancellation
and drain; they do not write the manual reproduction queue or its statistics.
Supported comparison counts are 3..20, with smaller counts rejected explicitly.
The CLI holds the exact claim binding through consumer exit. The Autopilot
attempt lifecycle settles the result for the Triage role.

Workers use `ReplayExchange`/`ReplaySession` with private per-session `WorkerContext` state. That concrete context owns cookies, variables, the HTTP client and stateful bindings.

Triage consumes a smaller contract defined in `internal/triage/replayer_iface.go`:

```go
type SessionReplayer interface {
    ReplayIsolatedSession(context.Context, model.RecordingSession, string,
        time.Duration, []model.ResponseExtractionRule) ([]model.ExchangeResult, error)
}
```

The adapter creates a fresh worker context for each isolated observation, retains its configured transport, supplies a fresh cookie jar and applies the requested timeout. Triage does not construct HTTP clients or import `replayer`. Shared result and extraction types belong to `model`.

Candidate/control pairs keep their preparation prefixes and original occurrence identity. Confirmation compares the original finding criterion, not merely any anomaly produced by a replay. Control observation may additionally update statistical health monitoring without changing the confirmation decision. Cookie and variable state never leaks between isolated attempts.

Cancellation and transport errors propagate to the caller. A request failing before transmission is not evidence that the target produced a timeout. Redirect scope checks, bounded request expansion and bounded response capture are enforced by replay. Raw replay captures belong to confined private artifacts; normal finding views omit private response bytes.

The result's existing release callback owns both response headers and body.
Replay reserves header strings and containers before making independent copies;
global and session retention limits include that storage. Local capture limits
use shared model error identities, so triage keeps its model-only replay port.
An unavailable capture in a preparation step also makes the target comparison
inconclusive. Full headers remain usable for extraction when only the body is
truncated; a refused header capture never exposes a partial map.


## Response-derived variables

Manual extraction searches complete body bytes and owns only the captured value.
Headers remain usable when a successful response body is truncated. Existing valid
values survive; a missing body value marked unavailable by truncation blocks a
request that references it before transmission. A later complete capture restores
it. Independent requests and ordinary unknown literal placeholders retain their
existing behavior. Total variable-value lengths are bounded by the existing
32 MiB session memory ceiling, separately from raw-response reservations.

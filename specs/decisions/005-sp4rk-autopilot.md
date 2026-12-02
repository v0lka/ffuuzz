# ADR-005: Planner-led autopilot through sp4rk

## Status

Accepted design. Stages 1–10 implement contracts, the separate model caller,
durable task storage, shared scope/budget admission, four-profile RoleFactory,
native Planner, Recon, managed HTTP Fuzzer, task-owned active Triage and
snapshot-bound Reporter with sealed reporting/accounting. Workspace connects
their application orchestration to public REST/SSE and the React task UI.
The Autopilot workspace is available by default and can be disabled at startup.

Implementation, protocol checks and selected-model decision quality have separate
acceptance gates. See the [acceptance scope](../domains/autopilot.md#acceptance-scope).

## Context

FFUUZZ already supplies campaign execution, replay, finding triage and optional
local LLM workflows through sp4rk v0.15.0. Autopilot should coordinate these
capabilities without duplicating the fuzzing engine, weakening application
boundaries or giving model text authority over network traffic and lifecycle.

The existing LLM integration accepts final text and rejects tool calls. Agent
execution needs an independent protocol contract while retaining bounded local
transport, immutable configured profiles and safe provider errors. Model identity
is configured provenance; a configured name does not attest loaded weights.

## Decision

Use Planner as the primary agent through sp4rk Conductor. Planner chooses next
steps and delegates Recon, Fuzzer, Triage and Reporter through FFUUZZ's
`delegate_role`. One common RoleFactory creates fresh Executor/ContextWindow
instances and calls native `RunSubAgent`. Native profiles and events are reused;
FFUUZZ does not build a second general agent framework.

FFUUZZ TaskService owns durable plans/results, versioned permissions, shared
budgets, action identities, task/resource ownership, Stop and recovery. Consumers
define narrow ports; the CLI selects SQL/engine/model adapters. SDK best-effort
blackboard persistence and agent completion events do not authorize effects or
replace committed task state.

Step identity creation is likewise host-owned. Planner copies unused UUIDv5
choices from a deterministic per-task pool and preserves existing step IDs;
finite proposal schemas constrain step/dependency/result references. This keeps
canonical plan and receipt contracts without translating model-local labels.
The pool observes the existing cumulative 32-step capacity and grants no
dispatch permission, additional inference or new budget.

The implemented child boundary embeds four trusted profiles, fixes accepted
profile/input/backend provenance and a single dispatch claim, and uses exactly
one native SDK result collector. Strict role JSON and mandatory application
reference/postcondition checks precede commit. Failed or incomplete children
retain resource ownership for bounded deterministic cleanup; unresolved work
fences subsequent dispatch. The CLI explicitly supplies production readers,
execution adapters and host result verifiers for each role.

Add a separate bounded agent caller rather than relaxing existing strict text
workflows. It uses the selected local Chat Completions profile, no streaming,
one tool call per response, explicit server context/output bounds and strict
raw-envelope/tool validation. Child callers require explicit `finish`; host
validation still checks the persisted semantic result. v1 uses one inference
slot and one child at a time per task, releasing inference capacity during tools.

v1 operates on user-selected HTTP inputs and existing engine capabilities.
Recon is initially read-only; Fuzzer uses one frozen configuration/campaign/run
per step. Active Triage reproduction is gated on attempt identity, history,
ownership, cancellation and per-send controls. Reporter recommends priorities
from immutable sources; code renders facts and preserves all findings.

Stage 9 deliberately exposes separate trusted application methods between Planner
turns: capture a source, prepare its Reporter plan, execute native Planner/
RoleFactory, publish saved advice or factual fallback, then separately finalize.
These methods retain separate application responsibilities after stage 10
connects their sequence through Workspace. The Reporter has four read-only snapshot-bound tools; exact run
statistics and paged attempt facts confer no execution authority.

Stage 10 connects the sequence in a bounded Workspace application runner, woken
only by explicit user commands. `Planner.Submit` confirms durable acceptance;
TaskService owns work across observer disconnects. New inference needs meaningful
domain progress; waiting on owned work uses metadata reads. Questions pause it,
unavailable advice uses factual fallback, and Stop reporting waits for cleanup.
REST/SSE consumes an injected narrow capability with explicit safe DTOs. The React
workspace separates receipt, task state and observation freshness; cursor resets
use a consistent snapshot, late responses cannot roll state back, and reconnect
never submits commands. Startup recovery still never restarts accepted work.

The source records goal/input/scope history and the complete owned finding–run
manifest, including associations with deleted finding rows. Source facts and
final model accounting have separate cuts. Immutable `ReportSeal` retains exact
final JSON in prepaid document capacity; SQL seals only with settled permits/
attempts and actual matching accounting, then fences new target/model/attempt
admission. Lost acknowledgements retry metadata, not inference or effects.
Bounded source overflow keeps a factual summary with explicit completeness/
lower-bound flags; a missing full manifest cannot justify completion. Finalize
still requires current goal obligations and reconciled owned resources. Existing
JSON/snapshot storage suffices; no migration is required.

An explicit user Start accepts the displayed plan and constraints. Stop fences
new dispatch immediately and reconciles owned work. Uncertain crash outcomes
are interrupted and observed, not automatically repeated. Initial continuation
creates a new task from retained results. Goal completion requires more than an
agent's finish message.

[ADR-007](007-user-approved-step-continuation.md) adds explicit user continuation
after required analysis questions. New host-issued step identities and a trusted
isomorphic pending graph preserve old execution history; normal model proposals
cannot waive or clone accepted work. Every child still has one dispatch claim,
and new work uses the same scope, deadline and shared budgets.

[ADR-006](006-host-verified-plan-preparation.md) adds a narrow pre-Start planning
handoff: a current, durably accepted proposal can end its native interaction
through a private host-verified PlanPrepared outcome. It grants no Start or task
completion authority. Normal Planner execution and all children retain explicit
finish; current ownership, messages, permissions, budgets and Stop remain
authoritative.

The host-prepared report also supplies a private reporting purpose to Planner.
Its accepted target, immutable source and plan version are verified before
inference. Reporting uses a focused native tool catalog without `propose_plan`, with delegation
arguments narrowed to that target/version rather than asking the model to
reconstruct them. Ordinary execution retains replanning; new analysis guidance
invalidates the frozen reporting source. An externally accepted newer plan can refresh the version-bound context
after collector exit and unchanged-source checks, within existing plan/task
budgets. The model still chooses its native action; the host never dispatches
Reporter implicitly. Strict primary agent calls send required tool choice;
auxiliary text calls retain their separate policy.

[ADR-008](008-host-verified-reporting-completion.md) tightens this handoff:
provider `finish` is unavailable until the exact assigned Reporter has settled.
New Workspace task completion requires grounded ready advice; factual fallback
remains available for partial/cancelled outcomes. Accepted legacy advisory seals
retain their policy and exact repair bytes.

## Consequences

- Planner remains responsible for flexible reasoning and choice of steps while
  deterministic application rules enforce external effects and final status.
- Existing services and manual workflows stay usable independently of autopilot.
- Separate role contexts and exact tool allowlists reduce accidental authority
  transfer from captured data or a child role.
- Durable task input contents, action links, exact run/attempt history and
  bounded replayable events require application/storage work before safe release.
- Local-model tool compatibility and practical decision quality require separate
  validation; SDK integration alone does not establish either.
- Sequential children simplify cancellation, model capacity and attribution at
  the cost of parallel reasoning throughput in v1.

## Alternatives considered

- A deterministic Go plan scheduler replacing Planner's next-step decisions:
  rejected for the chosen product behavior; Go still enforces rules and cleanup.
- A new general multi-agent framework or a fixed independent pipeline for each
  role: rejected because native sp4rk execution primitives already cover the need.
- Broad tool access or relying only on profile groups: rejected because task
  scope, argument ownership and exact operations require host validation.
- Concurrent children, active crawl, hosted fallback and automatic crash resume:
  deferred beyond v1 to keep the first execution contract bounded and testable.

## Related

- [Autopilot domain](../domains/autopilot.md)
- [Role contracts](../contracts/autopilot-roles.md)
- [Application boundaries](../architecture/layers.md)
- [LLM transport](../infrastructure/llm-providers.md)

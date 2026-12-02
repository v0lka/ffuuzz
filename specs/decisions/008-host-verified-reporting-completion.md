# ADR-008: Host-verified reporting completion

## Status

Accepted. Extends ADR-005's reporting handoff while retaining native sp4rk
Planner/RoleFactory execution. It does not change model, context or task budgets.

## Context

A verified reporting target already exists before its Planner interaction. The
previous catalog allowed native `finish` before the target was delegated. That
ended a completed Planner turn with no Reporter result and could still produce
an eligible factual fallback. A prompt alone cannot establish that postcondition.

## Decision

The trusted reporting binding supplies `FinishAllowed` to the native Planner
adapter. Before every provider call it rechecks task/source/plan provenance and
observes whether the exact target delegation has settled without pending cleanup.
Until then, the provider catalog omits `finish`. Reads, questions, exact target
delegation and Stop remain available. After the real delegation settles, `finish`
is restored; a final fresh postcondition check still precedes accepted success.
An early or fabricated finish cannot acknowledge a decision or complete the turn.
Once the exact target has settled, `delegate_role` is removed from the outbound
catalog: observing its retained result uses the read tools. The SDK registry and
host idempotency remain intact, while a repeated unadvertised delegation is
rejected before acknowledgement. Ordinary execution catalogs are unchanged.

The strict primary AgentCaller supports a host-only `AllowDeferredFinish` option
for this catalog lifecycle. It still requires a nonempty native tool catalog,
`tool_choice=required`, one advertised valid native call and bounded private
history/accounting. Structured child connections reset this option and continue
to require their native finish. No public configuration or model instruction can
enable it. No host-generated tool call, arguments, finish or child result exists.

New Workspace reports require a committed grounded Reporter `ready` result for
task completion. Missing, partial, failed or unavailable advice still produces a
factual report, with `reporter_required=true`, explicit limitations and an
ineligible completion status. Questions still pause for answers. Stop always
retains its cleanup/cancellation semantics. The lower-level publication service
retains its explicit advisory mode for trusted independent callers.

The requirement is sealed with the output. Repair of an already accepted legacy
advisory seal preserves its exact bytes and policy; it never upgrades that seal
or repeats inference. New Workspace seals always use the required policy.

## Consequences

- A reporting turn cannot silently succeed before its assigned role runs.
- Model/backend/budget failures remain bounded and visible; fallback is still
  available without claiming successful completion of a new Workspace task.
- Native reads, user questions and Stop retain their ordinary checks.
- Selected-model decision quality still requires independent live acceptance;
  this decision does not guarantee arbitrary model reasoning or valid arguments.

The frozen reporting catalog also omits `inspect_inputs`. Its `get_step_result`
schema admits only the assigned Reporter ID, including in the sanitized provider
schema. Unrelated analysis-step reads fail native admission before acknowledgement
or authorization. Ordinary execution retains its original analysis/read tools;
Reporter retains its separate source-bound readers. This focuses the existing
handoff without selecting an action or manufacturing native finish.

## Related

- [ADR-005](005-sp4rk-autopilot.md)
- [ADR-007](007-user-approved-step-continuation.md)
- [Role contracts](../contracts/autopilot-roles.md)

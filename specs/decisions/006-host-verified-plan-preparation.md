# ADR-006: Host-verified pre-Start plan preparation

## Status

Accepted. Regression, product and selected-model verification are separate
checks described in the [acceptance scope](../domains/autopilot.md#acceptance-scope).

## Context

A valid pre-Start proposal already supplies an application-verifiable planning
postcondition: an immutable accepted plan awaiting the user's separate Start.
Requiring another model decision solely to emit `finish` adds no execution
authority or plan evidence. The general Planner and child contracts must still
reject implicit plaintext completion and unverified results.

## Decision

Retain native sp4rk Conductor and introduce one typed, host-owned PlanPrepared
interaction outcome. Only the actual pre-Start `propose_plan` tool can create
its private proof. Proposal acceptance checks the current acknowledged decision
inside the same CAS. Proof binds the interaction claim and epoch, goal version,
selected inputs/constraints/limits, exact normalized accepted plan and exact
persisted command receipt. A lost write acknowledgement can be reconciled only
by exact receipt readback, without repeating inference or dispatching effects.

A trusted callback rechecks the proof at the native SDK PauseChecker boundary.
If the final permitted iteration saves the proposal before the SDK returns a
partial result, the same callback and a successful final proposal trajectory can
establish the handoff. No synthetic SDK finish or model-selected outcome is
created. Other SDK errors, arbitrary pauses, plaintext and failed tools remain
failures.

The final Planner-turn CAS revalidates proof against current durable facts and
the original interaction cancellation context. New unapplied guidance/answers,
unanswered questions, a changed plan/goal/selection, Start, Stop or ownership loss
prevent prepared success. Pending guidance also fences explicit Start. Failed
or interrupted preparation retains accepted history and pending messages.

Successful preparation completes only the interaction, recording an optional
`prepared_plan_version` on its durable PlannerTurn and a fixed host reply. The
public task remains Ready without a Start timestamp or execution approval. An
existing Ready plan cannot create proof; restart does not reconstruct it or
resume model work. Normal Planner interactions and every child role continue to
require explicit `finish`. All scope, permission, budget and effect guards remain
in force.

## Consequences

- Pre-Start planning can finish at its verified durable postcondition without a
  second model call devoted to protocol closure.
- A small private proof boundary and repeated CAS checks are required; model
  text and SDK completion status alone remain insufficient.
- No new public task state, endpoint or storage migration is needed. The
  optional turn audit marker uses existing JSON document storage.
- Protocol adherence and practical model quality still require separate
  acceptance evidence; this decision establishes neither by itself.

## Alternatives Considered

- Keep mandatory model `finish` after every successful proposal: preserves one
  completion path but spends another inference without adding plan evidence.
- Accept plaintext or coerce it to `finish`: rejected because text cannot prove
  durable acceptance, current authority or child result correctness.
- Replace native orchestration with a second agent loop: rejected; the SDK's
  cooperative pause boundary already supports the narrow handoff.

## Rejected proposal correction

A malformed plan graph or incompatible source can be rejected before any plan
write is dispatched. Preparation validates such content against the current
acknowledged decision, then returns the ordinary error observation so Planner can
correct it within the existing native decision and task budgets. The same checks
are repeated during CAS acceptance. Rejected proposals create no plan, plan receipt,
child or replan spend and cannot satisfy PlanPrepared.

Changed authority, capacity limits, unknown read failures and uncertain write outcomes
retain the terminal fence. A missing or conflicting receipt after dispatch is
not treated as permission to retry the model or write. Exact receipt readback
remains the sole confirmation for an ambiguous successful commit.

## Related

- [ADR-005: Planner-led autopilot](005-sp4rk-autopilot.md)
- [Role and Planner contracts](../contracts/autopilot-roles.md)
- [Autopilot domain](../domains/autopilot.md)

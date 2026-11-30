# ADR-007: User-approved continuation of a blocked step

## Status

Accepted. Implements same-task recovery of a required analysis child returning
`needs_input`, while preserving the single dispatch identity of every old step.

## Context

A child's `needs_input` result commits an immutable Delegation and questions.
Answering previously returned the task to Running, but the original required
step could neither be dispatched again nor be removed by an ordinary model
plan. Even a newly completed step could not fulfil that historical obligation.
Answers must not silently repeat Fuzzer/Triage effects or waive the user's goal.

## Decision

`CompleteDelegation` assigns each child question its own `origin_delegation_id`.
After the questions of a required analysis child have been answered, typed tasks
remain WaitingUser for an explicit user `ContinueStep` command. Planner questions
retain their existing answer flow; Reporter uses its separate frozen-report
handoff. Legacy questions without provenance remain readable and are never
matched to a child by their prose.

The command checks the exact step, Delegation, question/answer identities,
revision, current Start/scope/goal, normal budgets and real owner quiescence.
Unknown work cannot be approved away. Any prior accepted effect additionally
requires explicit user acknowledgement. No model tool exposes this command.

One CAS creates a trusted continuation record and a new accepted plan. The host
clones the blocked step and its pending, unlaunched descendant graph under unused
host-issued IDs, rewriting only internal dependency/result references. Roles,
objectives, Required flags, completion conditions, snapshots and external
dependencies stay fixed. Accepted descendants cannot be cloned. No old step,
claim, result, action, resource or attempt is rewritten. A private isomorphic-plan
proof permits only this user-authorized exception to the ordinary no-cloning
guard; `propose_plan` itself has no waiver authority.

The record binds the predecessor-to-successor map, exact questions/answers,
goal/plan/policy identities and the accepted receipt sequence. Persisted mappings
are verified against their earlier and newly accepted plans. Successor IDs must
first occur in the new plan, so links move forward and cannot branch or cycle.
Retries retain the first successor and cannot spend another plan or child slot.

Normal Planner/RoleFactory dispatch runs fresh children. Their optional outer
`roles.Input.continuation` contains the exact host-bound clarification history;
it is sealed by the ordinary input SHA, not reconstructed from a model summary.
Aggregate input limits fail closed before plan commit; content is never cut to fit.
All inference, child launches, HTTP work, replans and elapsed time use the existing
task budgets. Restart never resumes work automatically.

An original obligation is fulfilled only by a validated chain ending in an
actually committed typed ready result. This is distinct from goal supersession:
GoalVersion and historical statuses stay unchanged. Reports retain previous
attempts, counters and limitations. Only known reconciled historical gaps covered
by a ready continuation may become nonblocking; missing evidence, an incomplete
manifest, inexact counts and unknown work remain blockers. Snapshot facts include
continuation provenance, preventing publication from an earlier stale source.

## Consequences

- Users can answer and explicitly continue a blocked required role in the same
  task without granting new permissions or erasing prior effects.
- Cloning pending descendants spends existing cumulative step capacity and one
  replan, but leaves literal dependency/source authorization unchanged.
- Answer receipt, pending continuation approval and task completion are distinct
  UI states. Previously accepted effects require a visible acknowledgement.
- Reserved Stop/cleanup control stays independent of model availability.
- JSON document fields and public DTOs are additive; no SQL migration is needed.

## Alternatives considered

- Reset the original Delegation/claim: rejected because it loses single-dispatch
  provenance and can replay an uncertain effect.
- Let Planner waive old required steps: rejected; model output cannot release
  user obligations.
- Automatically continue after an answer: rejected because it can hide new HTTP
  work behind an apparently informational reply.
- Resolve all dependency IDs through implicit aliases: deferred; cloning the
  pending graph preserves the existing literal ownership checks in v1.
- Require a new task for every question: rejected for the interactive workflow.

## Related

- [Planner-led autopilot](005-sp4rk-autopilot.md)
- [Autopilot contracts](../contracts/autopilot-roles.md)
- [Autopilot domain](../domains/autopilot.md)

# ADR-010: Bind new plan roles to an explicit task intent

## Status

Accepted. Optional creation-time planning intent preserves unrestricted legacy tasks.

## Context

The saved-recording acceptance goal requests one Recon step and subsequent host
reporting. A native schema that admits all four roles cannot ensure this goal:
GPT-OSS produced a valid Fuzzer plan instead. Prompt wording and HTTP permissions
are separate from the user's chosen kind of work. Reporter also advertised
finding readers when its immutable source contained no finding identities.

## Decision

Task creation accepts `planning_mode`: omitted/empty means the existing
unrestricted plan; `saved_analysis` permits only new Recon identities. The UI
exposes this choice. Application validation accepts only the closed enum, saves
it once, and returns it in task/report projections. Goal wording, model output,
configuration updates and answers cannot change it. It grants no permissions;
ordinary scope, Start, budgets, Stop and effect admission still apply.

Both public plan admission methods check new identities in the same task CAS
as acceptance. Existing identities remain subject to immutable definitions,
required obligations, dependency and history checks. Explicit user continuation
keeps its existing private graph-cloning proof and does not acquire new roles.

Native plan schemas mirror this admission: unused IDs appear only in permitted
role branches; historical IDs appear only in their original role branch.
Branches remain complete closed objects for the pinned native parser. Initial
context and fresh boundaries carry `planning_mode` and `allowed_new_roles`.
Changing trusted intent invalidates an interaction's bound tool catalog.

Workspace can append one host-prepared Reporter through a private source-bound
method. Admission requires exactly the current accepted steps plus the canonical
Reporter derived from one owned immutable report source, with fixed objective,
input, dependencies and optional status. Source facts and mode are checked
against the current document inside the same CAS. Ordinary plan/source/budget
checks remain. Public callers and model tools cannot use this exception.

Reporter advertises finding detail/evidence readers only when the accepted
source includes findings. Empty manifests retain report and step readers and
native finish. Incomplete manifests still expose incompleteness, exactness and
gaps; absence of readers does not prove a complete inventory or task success.

The optional intent is appended with omission semantics to creation fingerprints
and report-fact hashing. Empty legacy tasks retain their existing identities and
digests. Nonempty intent enters report provenance. No database migration is needed.

## Consequences

- A caller explicitly selects saved analysis; FFUUZZ does not infer it from prose.
- Saved analysis narrows new analysis roles and still uses the existing Planner,
  RoleFactory and application reporting flow.
- Unrestricted tasks retain the four-role workflow. A different workflow requires
  a new task with its intended mode; revising the goal does not change authority.
- Narrower schemas prevent known invalid role choices. They do not guarantee model
  quality, readiness, successful reporting or completion within a finite budget.

## Related

- [Autopilot contracts](../contracts/autopilot-roles.md)
- [User-approved continuation](007-user-approved-step-continuation.md)
- [Host-verified reporting](008-host-verified-reporting-completion.md)

## Effective native reporting capability

Ordinary Planner interactions advertise new Recon/Fuzzer/Triage identities
according to task intent. Workspace alone supplies new Reporter steps after
capturing their immutable report source; ordinary native schemas retain Reporter
branches only for already accepted Reporter identities. Initial/fresh
`allowed_new_roles` therefore excludes new Reporter work. Legacy trusted plan
admission still accepts an owned report source, and accepted history is retained.
This capability narrowing changes neither storage nor effect permissions.

Ordinary unrestricted planning is named explicitly `unrestricted` in model
context, while persistence retains its compatible empty default. Static phase
prompts rely on the actual `allowed_new_roles` rather than repeating a
saved-analysis restriction in every task. A producer-role rejection carries the
closed `PLAN_SOURCE_ROLE_INVALID` explanation; no IDs or tool prose are echoed.

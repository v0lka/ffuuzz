# Autopilot → roles and application capabilities

## Status and overview

This document defines the implemented v1 wire and execution contracts for stages
1–10. Runtime composition and the owner map are described in the
[implemented foundation](../domains/autopilot.md#implemented-durable-foundation);
the separate agent caller is specified in [LLM transport](../infrastructure/llm-providers.md#agent-caller-and-application-integration).
Immutable source capture, sealed report publication and Finalize remain distinct
application operations.

Public routes, safe DTOs, explicit command ownership and observation rules are
specified in the [Workspace boundary](#public-workspace-boundary-10).
Startup availability is defined in the
[application availability contract](../domains/autopilot.md#product-acceptance-and-startup-availability-11).
Product and model checks retain separate
[acceptance criteria](../domains/autopilot.md#acceptance-scope).
`schema_version: 1` versions the implemented role payload contract; specs remain
living documents under [META](../META.md).

Planner owns next-step decisions. FFUUZZ owns all identities, acceptance,
authorization, budgets, effects, result validation and terminal state.

New RoleFactory inputs also preserve the original task's `task_goal` alongside
the assigned `objective`. This is bounded user context, not permission or a
replacement for the accepted step. It uses the same 4096-byte goal bound and
is covered by the immutable input hash. Nonempty goal context must match the
current task inside delegation acceptance CAS; stale preparation is rejected.
Continuation size preflight includes it. Legacy v1 inputs may omit the field
and retain their original bytes; retained executions are never rewritten.

RoleFactory supplies an effect-free candidate preflight to sp4rk's native
`SetFinishGuard`. A well-formed candidate rejected with `ErrRoleResult` receives
fixed reference guidance within the same invocation, at most three times and
within the existing role/task inference limits. Rejected finish candidates are
not committed results or new delegation claims. No campaign, replay attempt or
unknown effect is retried by this guard. Authority, cancellation, conflict and
infrastructure failures terminate inference; malformed wire payloads stay fatal.
Orphaned private continuation from a rejected finish is cleared. The mandatory
host postcondition check after native collection and final acceptance remain;
a candidate preflight cannot authorize publication or replace them.

Ordinary native planning advertises new analysis roles only (Recon/Fuzzer/Triage,
subject to task intent). Reporter identities are prepared by Workspace from an
owned immutable report source; a retained Reporter branch admits only accepted
Reporter IDs. Trusted legacy plan admission still validates report snapshots.
Pre-Start content rejection proven before dispatch may be corrected within the
same decision budget; authority changes and uncertain writes remain fenced.
Three rejected plan proposals end the interaction without synthetic completion.


Task creation optionally selects immutable `planning_mode`: omission/empty
preserves unrestricted planning; `saved_analysis` permits only new Recon steps.
This is explicit user/client intent, separate from HTTP permission and from the
internal Planner prompt phase. It changes no scope, budget, Start, Stop or effect
permission. Goal edits and answers cannot change it. Both PutPlan and ProposePlan
check it inside task CAS. Initial/fresh model context includes `allowed_new_roles`;
new IDs are bound only to those roles, while existing IDs retain their original
role branches and all immutable-history/required/dependency checks. Empty legacy
creation fingerprints and report facts remain byte-compatible. Nonempty mode is
included in report provenance. See [ADR-010](../decisions/010-task-planning-intent.md).

Workspace appends its exact source-derived Reporter using a private admission
method: exactly the current plan plus one canonical optional Reporter, with an
owned source whose facts and intent still match inside acceptance CAS. This
exception is unavailable to model tools and public plan callers. Explicit user
Continue retains its existing graph-cloning checks and shared limits.

Each new Planner interaction advertises tools for the persisted task phase.
Before user Start, `delegate_role` and `get_step_result` are omitted, including
interactions woken by messages or answers. After Start, a fresh interaction can
advertise those tools; execution still passes the current authorization checks.
`PlanningOnly` alone does not define this boundary.

The same fresh task view binds the native descriptors and compiled admission
schemas for the entire interaction. Planner `inspect_inputs.snapshot_id` and
non-Reporter plan snapshot sources enumerate only selected `InputRefs`;
`propose_plan.constraints_ref` enumerates the selected policy before Start and
the approved policy after Start. Recording, operation, exchange and task UUIDs
inside a page are not input snapshot references. Reporter retains its separate
host-prepared report snapshot domain and host ownership/kind validation.
Host-issued new step UUID choices, dependencies, `step_result` sources, versions
and delegation remain available for legitimate replanning within the same
Conductor.

With no selected inputs, `inspect_inputs` is omitted and ordinary plan inputs
can use only `step_result` sources. Without a policy reference, `propose_plan`
is omitted. No empty enum or wildcard reference fallback is advertised. A
trusted change to selected inputs, the effective policy or Start phase ends a
stale interaction before its next inference; a new interaction builds fresh
schemas. Changes during inference retain the decision/ACK fences. Ordinary
replans do not change this fixed reference binding.

Typed plan admission also validates role/source compatibility before Start:
Recon requires at least one selected snapshot (dependency results cannot replace
its inventory); Fuzzer accepts selected snapshots and/or Recon results; Triage
accepts only Fuzzer results; Reporter accepts one owned report snapshot. Future
result references must name a dependency with the correct producer role. Native
schemas retain complete closed role branches for permitted new roles and retained identities; host validation remains
authoritative for source membership, producer relationships and snapshot kinds.

The Planner tool description distinguishes snapshot selectors
`{kind:"snapshot",id:...}` from future result dependencies
`{kind:"step_result",step_id:...}`. A future result names the producer's issued
step UUID and the same dependency; it does not assert that execution already
happened. Triage plans use Fuzzer result dependencies. The planning prompt
retains these roles' distinct responsibilities; no additional task mode or
mandatory fixed analysis graph is introduced.

Native plan branches present `role` before `id`. Already closed tool schemas
retain their declared property order during both host and model-caller
compilation. The sp4rk v0.18 OpenAI adapter converts parameters back to maps;
FFUUZZ's existing transport boundary restores only their order after checking
structural equality with the admitted, provider-sanitized schema. A changed
constraint or tool identity is rejected. This happens before exact context
counting, so preflight and generation still receive identical final bytes.
The complete closed branches, issued-ID bounds and role/source admission
language remain unchanged; no properties are factored onto an incomplete union.

Recon's two readers bind snapshot sources from the immutable role input and
page sizes 1 through 16, retaining the same integer bounds and host checks.
With one snapshot it is host-bound and `snapshot_id` is absent from the schema;
only optional `offset` and `limit` are accepted. With multiple snapshots,
`snapshot_id` is required and enumerates the exact allowed snapshots. Omitted
page fields default to `offset=0, limit=16`; `{}` reads the first page of a sole
snapshot. Follow `next_offset` until null. Explicit null, empty, out-of-range or
unknown arguments remain invalid. Recon never accepts Planner's `view` field.
Descriptors and profile instructions repeat this guidance; the pinned provider
sanitizer preserves enum/description, while examples/default are not relied on.
Invalid arguments are rejected, never clamped or silently replaced. All task,
model, iteration, target and response-size limits remain unchanged.

The application also selects a static trusted Planner prompt mode from that
same task view: `planning` before the persisted Start timestamp and `execution`
after it. Model text, tool output and the original goal cannot choose a mode.
Execution mode continues the accepted plan while retaining legitimate
model-chosen replanning for new guidance, evidence or unmet work. It does not
select or dispatch a step automatically. The selected mode changes no tools,
permissions, budgets, completion rules or child profile.

The host-prepared Reporter handoff additionally selects an internal `reporting`
prompt mode. Workspace supplies a private binding to the accepted Reporter step
and its task-owned immutable report source. The binding is checked before model
resolution and again at fresh boundaries against current plan membership,
source identity/SHA and report facts. Initial context and each fresh boundary
carry `reporting_step_id`; the original goal and exact delivered guidance are
retained. The reporting `delegate_role` schema enumerates only that verified
step and its accepted plan version; other interactions retain the ordinary
delegation schema. This mode is not a task state or a public request field. It grants no
permission and performs no automatic child dispatch: Planner still chooses
native reads, questions, delegation, Stop or finish, with the same effect checks
and result validation. Reporting omits `propose_plan`: its analysis source is
already frozen. Ordinary execution retains that tool and legitimate replanning.
New guidance or a changed source invalidates stale reporting context and can
resume ordinary execution; Reporter recommendations remain advisory. An externally
accepted newer plan may
require a fresh reporting interaction because the old schema fixes its version.
Refresh is bounded by `MaxPlans`, requires the same verified target/source/facts
and prior collector quiescence, and never retries unchanged attempts or closed
model/provider failures. Task budgets are not reset. Reporting identities include caller key,
target, source and plan version; ordinary identities remain unchanged. No storage
migration is required.

Planner `get_task_context` likewise accepts optional page arguments: `{}` means
`offset=0, limit=8`. Explicit limits remain 1–8, offsets 0–32, and null/unknown
fields are rejected. Planner `inspect_inputs` retains its separate explicit
snapshot/view/page contract; these defaults do not broaden its arguments.

Initial context retains the goal, goal version, task identity and phase. The
mandatory fresh boundary supplies authority and bounded reference lists before
inference, avoiding duplicate UUID/candidate metadata in that initial message.
The initial message carries no input/policy lists, limits, issued-ID pool or
execution brief. The mandatory boundary retains selected input and effective
policy references, limits and unused `new_step_ids`. `get_task_context` returns
only task identity, the observed `plan_version`, usage, bounded accepted-step
pages, offset/limit and `task_completed`. It does not repeat the goal, phase,
policy/input references, limits, execution brief or issued IDs in retained tool
history. Page version identifies its observation if the accepted plan changes.
Omitting duplicate metadata never removes the mandatory fresh-boundary
admission/ACK fence or changes the original goal and delivered user guidance.
Before the model call, outgoing history retains the newest full trusted
boundary. Older user-role packets are compacted only when their exact strings
were returned by that interaction's trusted Boundary port: their complete
`user_messages` are retained, or the old packet is omitted when that list is
empty. The original input occurrence is protected even when byte-equal to a
registered packet. System, tool and model messages, and unregistered user JSON,
are unchanged. This changes neither SDK trajectory nor durable message/ACK
history; AgentCaller estimates the actual projected outgoing request.
After Start, each mandatory fresh boundary includes advisory
`execution_context`:

| Field | Meaning |
|-------|---------|
| `current_plan_version`, `plan_step_count` | Current accepted plan version and its full step count |
| `next_plan_version`, `replan_budget_available` | Next version when plan/replan capacity remains; otherwise zero/false; not an authorization grant |
| `candidate_count` | Total structurally eligible candidate count in this observation |
| `candidate_steps` | At most eight accepted step references, each containing only canonical `id` and `role` |
| `truncated` | Candidate references were omitted by the page or serialized-size bound |
| `owned_work_pending` | Existing owned work or cleanup still requires application observation |
| `failed_step_count` | Exact count of current non-superseded failed, cancelled, interrupted, partial or needs-input steps |
| `failed_steps` | At most eight retained `{id, role, status, failure_code, cleanup_pending}` observations; failure codes are closed safe categories |
| `failed_steps_truncated` | Failure samples were omitted by the page or serialized-size bound |

Candidates reuse RoleFactory's state, dependency, deadline and unknown-work
checks, exclude superseded steps and every step with an existing Delegation,
and must match the immutable planned role. No candidates are suggested while
owned work remains active. Current permission, scope, inputs, budget and effect
admission are still checked independently at invocation. Empty or truncated
candidates do not establish goal completion; Planner can read further plan
pages and retained results before choosing a permitted step or justified replan.

Before emitting a decision boundary, the refreshed task must still match the
accepted decision's goal/plan versions and selection hash, with no Stop,
terminal state or unanswered question. A changed view fails before inference
or message acknowledgement. Each projection remains at most 32 KiB; only
advisory candidate/failure samples may be removed to fit; their total counts
remain intact and truncation flags become true. Goal text, selected
references and the exact acknowledged message batch are not silently shortened.
Decision creation selects at most 16 messages and 28 KiB of encoded message
payload, and also serializes the complete prospective boundary before fixing
its message IDs in the metadata CAS. Selected references, issued `new_step_ids`
and the execution brief share the same 32 KiB envelope. Messages that do not
fit are deferred unchanged and remain unapplied until a later decision shows
them and a valid response acknowledges that exact batch.
An envelope that still does not fit fails. A proposed version other than the
current version plus one is an identity conflict; actual plan/replan capacity
exhaustion remains a limit failure.

Post-Start proposal admission runs in the same metadata CAS as plan acceptance.
An otherwise admissible next version with unchanged ordered step definitions,
constraints and input version returns the fixed Planner tool error
`NO_PLAN_PROGRESS` (application conflict), without accepting another plan or
consuming replan capacity. A trusted goal revision not yet covered by an accepted
plan permits a new version even if the retained work remains suitable. Planner
must inspect retained results and choose a materially changed permitted recovery,
ask the user or finish with the gap; a fresh ID/version alone grants no replay.
Three rejected `propose_plan` results with `NO_PLAN_PROGRESS` or
`IDENTITY_CONFLICT` end that interaction with `ErrNoProgress`, leaving two
correction opportunities. Reads, successful-looking tool replies and observing
an existing delegation do not reset the count. Only a trusted fresh boundary
change in goal version, plan version or execution context resets it. No finish
or successful task outcome is synthesized; existing cumulative budgets remain
authoritative.

Initial context, decision boundaries and successful plan proposals distinguish
`planning`, `awaiting_user_start` and `executing`, exposing `start_approved` and
`execution_allowed`. These flags describe phase; scope/tool/budget/ownership
checks still authorize every effect.

The exact pre-Start PlanPrepared proof, native PauseChecker/final-iteration
handling, receipt readback, final CAS, pending-guidance fence and restart behavior
are defined in [ADR-006](../decisions/006-host-verified-plan-preparation.md).
Only a proposal accepted by this interaction's current acknowledged decision can
establish preparation. An existing Ready plan, SDK failure or printed text cannot.
The task remains Ready without Start; ordinary post-Start interactions and every
child still require explicit native finish.

## Entities and identity

| Entity | Target responsibility |
|--------|-----------------------|
| `Task` | User goal, lifecycle, selected backend, deadline and current constraints |
| `Plan` | Immutable version of steps, dependencies, input sources and postconditions |
| `Step` | One semantic unit of role work, with stable server-accepted identity |
| `Delegation` | At most one accepted invocation of a task step |
| `StepResult` | Validated immutable role output and server-owned completion metadata |
| `Action` | Durable identity/request key for one external side effect |
| `ResourceLink` | Task/action ownership of exact operation, campaign, run or attempt |
| Snapshots | Input contents/versions, constraints and report sources with digests |
| Messages/questions/events | Bounded user interaction and ordered sanitized history |

IDs are opaque canonical UUIDs scoped by the server. A task's mutable `revision` supports
compare-and-swap; `plan_version` identifies an immutable plan. They are distinct.
Delegation uniqueness is `(task_id, step_id)`, not `(task_id, plan_version,
step_id)`. Plan version is provenance. An unchanged step may be reused in a new
plan; a changed objective, input or execution configuration needs a new step ID.

FFUUZZ issues new step identities. A deterministic UUIDv5 pool is derived from
the task ID and slot, with at most 32 cumulative retained step identities across
all plan versions. Existing IDs, including older canonical host-created steps,
are retained; only the remaining capacity is offered as unused `new_step_ids`.
Each mandatory fresh decision boundary exposes that
bounded list. A model copies a different listed unused ID for each new or
changed step and preserves the exact ID/definition of an unchanged step.
The model-facing proposal schema restricts step creation IDs to the
interaction's existing/issued choices through an exact finite pattern. Dependency
and `step_result.step_id` fields retain canonical UUID schemas. Before plan
commit, host DAG validation requires every dependency to name a declared plan
step without cycles; source validation additionally requires each result source
to name a declared dependency. Being an unused issued ID alone grants neither
property. Removing repeated finite cross-reference lists changes no accepted
plan language or effect admission.
Ordinary replans retain those choices within one Conductor; the fresh unused
list excludes identities already committed during the interaction.

The pool creates no saved steps or reservations and needs no extra inference,
allocation request or persisted pool table. Repeating a proposal keeps the same
canonical wire IDs, command identity and receipt semantics. Delegation and
result reads still require actual committed task-owned steps. Duplicate IDs,
unknown dependencies, cycles, changed definitions under an old ID and arbitrary
labels or unissued creation UUIDs are rejected. FFUUZZ does not translate or silently
repair malformed model identities. Unused choices confer no Start approval,
permission or additional budget; retained historical steps still consume the
same cumulative 32-step capacity.

Planner plans with `input_version: 1` bind strict `input_sources` and may name an earlier step's future `step_result`; the server
resolves the actual result reference after completion. Planning never requires
inventing a future database result ID. The server validates acyclic dependencies,
source membership, role schemas and required postconditions before execution.
Prepared role input contains resolved references. A planned snapshot uses
`{kind: "snapshot", id: UUID}`; a future dependency uses
`{kind: "step_result", step_id: UUID}`. The server resolves the latter to an
accepted dependency's retained Delegation ID, without changing the immutable
step input. Only trusted user selection grants snapshot membership.

Planner tool schemas explicitly advertise canonical lowercase UUIDs for step IDs
and step/snapshot/constraint references. The model copies host-issued new step
IDs and existing references; UUID generation belongs to FFUUZZ. Planned source objects are closed alternatives,
with unique sources: exactly `snapshot` + `id` or `step_result` + `step_id`.
Only Fuzzer accepts `completion_condition`; Reporter accepts exactly one
snapshot. The advertised structural grammar matches the host parser and
the native SDK admission boundary. Arguments that fail the advertised schema
cannot acknowledge pending guidance or persist a plan. Scope membership, ownership, dependency
semantics and execution permission remain separate host checks.

Planner and all four children share the closed `MODEL_*` failure family defined
by `contract.ModelFailure`: configured-context overflow, missing/invalid tool
responses or arguments, incomplete/refused output, request rejection,
unavailability, authentication and rate limiting. Only allowlisted codes and
fixed application text enter tool results, retained failures or public views.
Raw provider/SDK errors, response bodies, reasoning, prompts, endpoints and
credentials are not copied into that family; unknown codes are not passed
through. Cancellation, Stop and shared-budget failures retain precedence. See
the exact [agent failure categories](../infrastructure/llm-providers.md#agent-caller-and-application-integration).

The configured local context defaults to 8192 tokens. Each frozen backend's
effective cap is shared by AgentCaller and native Planner/child ContextWindows;
a mismatch fails before provider dispatch. This is the operator's declaration
of the loaded context, not automatic capability discovery or permission to
resize/reload the model. Output, context and aggregate task budgets stay
independent checks.

Raw provider reasoning has one private transport exception for GPT-OSS native
tool-loop continuity. An interaction-local caller session replays it only into
the next exactly matching assistant/tool wire history. It stays outside SDK
messages/trajectory, role input/output, task persistence, events, logging and
the UI. It grants no permission and cannot establish a native call or finish.
Fresh child interactions receive empty sessions; finish, failure, cancellation
and runner cleanup discard them. The caller validates identity/continuity and
counts these bounded bytes before inference admission, preserving the same
context, output and task budgets. See the [private transport contract](../infrastructure/llm-providers.md#agent-caller-and-application-integration).

## Role input

The server constructs a child input with these required fields:

```json
{
  "schema_version": 1,
  "task_id": "11111111-1111-4111-8111-111111111111",
  "plan_version": 1,
  "step_id": "22222222-2222-4222-8222-222222222222",
  "role_id": "recon",
  "objective": "Inspect the selected inputs",
  "constraints_ref": "33333333-3333-4333-8333-333333333333",
  "input": {"sources": [{"kind": "snapshot", "id": "44444444-4444-4444-8444-444444444444"}]}
}
```

`input` has strict required `sources`: 1–64 distinct `{kind,id}` references,
where `kind` is `snapshot` or `step_result`, and `id` is a canonical UUID.
Fuzzer additionally accepts `completion_condition`, defaulting to
`run_terminal`; other roles reject that field. Reporter requires exactly one
snapshot source. Its references address authorized
snapshots/results, not arbitrary paths or URLs. The host supplies selected
source identity and bounded redacted projections; secrets are resolved only
inside permitted execution adapters. Captured content remains untrusted data
and cannot grant tools, permissions or instructions. A `step_result` source is
the retained Delegation ID of an authorized accepted dependency with an
available result. Snapshot identity, kind, availability and source membership
are checked by the host preparation boundary.

Selected `input` inventories may bind an opaque `execution_ref` together with
`execution_sha256`. That pair addresses a separate task-owned private
`execution_input` snapshot, never a model-readable source. Its original sessions,
exchange UUIDs, sequence positions and per-exchange digests are captured with
the inventory metadata in one SQL snapshot, at most 64 recordings, 512 exchanges
and 4 MiB. Retention is at most 24 hours. A metadata-only inventory remains valid
for Recon but cannot provide execution bytes. Missing, expired or mismatched
private capture fails execution explicitly; current mutable recording contents
are never an equivalent replacement. Setup and target roles are fixed later by
the Fuzzer draft without modifying the original retained source.

| Child | Required input semantics | Output `data` semantics |
|-------|--------------------------|-------------------------|
| Recon | Selected input snapshot and inspection scope | Selected operations/exchanges, setup dependencies, usable coverage and missing inputs |
| Fuzzer | Exact input manifest, one frozen campaign draft and completion condition | Exact operation/campaign/run references, terminal facts or explicit accepted-running condition, measured counters and finding references |
| Triage | Exact run/finding references, bounded evidence and allowed verification scope | Evidence references, attempt references, detector verdicts and clearly advisory interpretation |
| Reporter | Immutable report snapshot reference and bounded summary/pages | `priority_finding_ids` subset and grounded `recommendations` |

Fuzzer defaults to `run_terminal`. A deliberately planned `run_started` condition
may return earlier, but preserves task ownership and an explicit pending
observation obligation; it cannot alone justify task completion.

## Role output and finish

Production child callers expose `WithStructuredFinish`, which creates an
immutable connection with strict native-call validation. The model-facing
`finish` tool advertises the complete role-specific result schema and takes
this UTF-8 JSON object directly, without an `answer` wrapper:

```json
{
  "schema_version": 1,
  "outcome": "ready",
  "summary": "Selected inputs are suitable for the next step.",
  "data": {"operation_refs": [], "exchange_refs": [], "setup_dependencies": [], "coverage": {"usable_operation_refs": [], "missing_inputs": []}},
  "limitations": [],
  "questions": []
}
```

All fields are required. Unknown/duplicate fields, nulls, surrounding prose,
trailing data and invalid references fail. `data` is validated by role;
`needs_input` requires questions and `partial` requires limitations.
`summary` is a nonblank string of at most 4 KiB. `limitations` and `questions`
are string arrays, at most 16 and 8 entries respectively, with nonblank entries
of at most 2 KiB each. All limits count decoded UTF-8 bytes and remain subject
to the total 32 KiB result limit. Larger data belongs in paged referenced
objects, not unbounded strings. Errors and
cancellation are server-owned states, not extra role-selected `outcome` values.

The provider must return a genuine native `finish` call with its actual call ID.
Its envelope and arguments pass the advertised finite schema, then the host
role parser checks byte bounds and conditional outcomes before any conversion.
Only then does the role runner serialize those exact validated argument bytes
into sp4rk's internal `{answer: string}` finish representation. The real call
ID/name are preserved; the final SDK trajectory action, encoded input and
output must match the captured call/projection. Both original structured
arguments and the encoded SDK wrapper remain bounded to 32 KiB; escape
expansion can reject a result, never raise a limit or truncate it.

The SDK/model descriptors contain the actual role-result schema, so tracked
window reservation and transport preflight account for the real wire schema.
The structured system profile removes only the duplicate fenced data example
and the legacy string-wire alternative; role policy, outcome guidance,
reference rules and UTF-8 byte bounds remain. No extra inference is introduced.
Direct callers without this capability retain the advertised legacy
`{answer: string}` contract. Planner's concise string finish is unchanged.
Printed JSON, function syntax or Harmony control text never establishes a
native call and is never salvaged into finish.

`ready` maps to a completed step only after required postconditions and reference
ownership are checked and the result is committed. A child's implicit text-only
SDK completion is rejected: sp4rk v0.18.0 also treats plain `end_turn` as finished.
The strict caller's `RequireExplicitFinish` and executor receipt/trajectory
checks enforce the child boundary. Raw reasoning/trajectory is not exposed in the UI.
Planner's explicit finish, or its narrow host-verified pre-Start PlanPrepared
handoff, ends only the current interaction; TaskService separately checks task
completion. The child explicit-finish requirement has no preparation exception.

`roles.Run` returns a fresh `ParseResult`-validated result. RoleFactory does not
repeat that same schema parse before and after the final verifier: both candidate
preflight/FinishGuard and the post-run factual verifier receive deep copies.
The post-run reference/ownership check, Fuzzer completion condition, cancellation
fence and `CompleteDelegation` validation before commit remain mandatory.

### Implemented role data schemas

Every field below is required; unknown fields, nulls and duplicate object keys
are rejected recursively. Reference arrays contain at most 64 distinct canonical
UUIDs. Empty arrays preserve valid zero-result, partial and needs-input cases.

| Role | Required `data` fields |
|------|------------------------|
| Recon | `operation_refs`, `exchange_refs`, `setup_dependencies: [{operation_ref, depends_on}]`, `coverage: {usable_operation_refs, missing_inputs}` |
| Fuzzer | `operation_refs`, `campaign_refs`, `run_refs`, `statistics_refs`, `finding_refs`, `completion_condition`, `pending_observation` |
| Triage | `finding_refs`, `evidence_refs`, `attempt_refs`, `assessments: [{finding_ref, evidence_refs, interpretation}]` |
| Reporter | `priority_finding_ids`, `recommendations: [{finding_id, category, comment}]` |

Recon dependencies, missing-input entries and Triage assessments have at most
64 entries; missing-input text and advisory interpretations are nonblank and at
most 2 KiB each. Reporter recommendations have at most 16 entries, nonblank
comments of at most 2 KiB and the finite category set defined below. The whole
answer remains limited to 32 KiB, even when every individual field is valid.

Fuzzer `ready` requires observed operation/campaign/run references. Result
`operation_refs` address owned background create/start operations; draft operation
refs address selected inventory operations. `statistics_refs` is empty or the
exact run UUID. `pending_observation` is true exactly for `run_started`; accepting
an early successful result requires the persisted observation obligation and a
live TaskService-counted observer. Default terminal readiness requires `FINISHED`,
not `STOPPED`/`FAILED`, and no unresolved owned work. Triage `attempt_refs` contain
all attempts of the exact delegation, bound to immutable evidence and actual
journal facts; readiness also requires actual owner drain. Reporter priorities and recommendations are
validated against the supplied immutable report snapshot. Syntax validation is
followed by the mandatory host reference and factual postcondition verifier.

### Implemented RoleFactory boundary

The factory requires explicit application ports for prepared inputs, scoped
tools, result verification and cleanup. It fixes dispatch claim, role ID,
profile/input digests, exact prepared input bytes, saved backend and model identity in
the Delegation before SDK work. Model configuration is immutable task
provenance; no profile or tool argument can override it. Input bytes survive
JSONB normalization through base64 encoding and retain their original digest.

TaskService shares the active-child registry across factory instances. The
dispatch claim permits one collector; repeated observations wait on durable
Delegation state and never acquire a second SDK channel reader. Observation
cancellation leaves accepted work running. Each child gets a fresh Executor,
tracked ContextWindow, strict caller and exact tool registry. The host checks
every invocation as well as the advertised descriptors. Native SDK events and
raw trajectory do not enter the public journal.

An orphaned same-epoch claim may run bounded cleanup/reconciliation and commit
`interrupted`; it never starts another child. A failed storage commit cannot be
reported as successful completion. Restart also retains provenance and marks
uncertain factory results interrupted, with owned pending cleanup recorded.

Candidate completion requires an explicit final `finish` trajectory action,
strict internal `{answer: string}` arguments after any validated structured-call
projection, matching SDK output and captured call identity, role JSON, host
verification and successful result commit. Failed, partial and needs-input
children run bounded deterministic cleanup without inference. Cleanup keeps
ownership, marks unresolved work unknown and records pending reconciliation;
it never allocates a new action identity to retry an unknown effect. Admitted
workers retain a private control capability while shutdown drains them, without
reopening new effects. CLI supplies the production role adapters.

### Implemented Fuzzer tools

`get_mutation_catalog` returns existing operator names, selected operation refs
and redacted origin/method/path details. Optional `offset` (0–64) and `limit`
(1–4) default to 0 and 4; details are paged and total/next offset are explicit.
`validate_campaign_draft` accepts exactly
`operation_refs`, `max_tests`, `workers`, `rps`, `duration_seconds` and
`mutation_categories` (`path_query`, `headers`, `json_body`, `params`). Limits
cannot exceed task approval. The host freezes the first validated private draft
and returns only its digest and selected refs; changing it conflicts.

Create/start/status/run/wait/stop tools accept an empty object and bind to this
step's owned identities. `list_findings` accepts `offset` (0–1,000,000) and
`limit` (1–16), always scoped to its exact run. Creation and run waits execute in
Go without inference polling. A start receipt reserves run identity before
preparation; ownership and the HTTP guard precede its effect. Stop uses the
existing run's monotonic cancellation control, including while waiting for a
user, rather than admitting another target action.

The preparation guard also requires a running task: a queued create/start may
fail if the task enters `waiting_user` before dispatch. Already running work
continues under its original instructions and current restrictions.

Early completed children retain exact run ownership and a durable observation
obligation. Their service-counted observer survives the SDK collector, follows
the task deadline and uses private control settlement during shutdown. Active
or unknown resources still block task completion. Lost acknowledgement recovery
observes retained links and never creates a replacement campaign/run.

### Implemented read-only Triage tools (8.1)

Triage resolves only explicitly selected completed Fuzzer dependency results.
The adapter verifies their accepted execution digests and owned campaign/run/
preparation links, then reads findings through exact run associations. One
task/step/plan/source-bound `triage_evidence` snapshot retains the first safe
projection, up to 64 findings and 4 MiB, for at most 24 hours. Missing, expired
or corrupt retained contents never trigger a newer live replacement.

`list_findings` accepts optional `offset` (0–64) and `limit` (1–16), defaulting
to 0 and 16. `get_finding_detail` and `get_finding_evidence` accept exactly one
canonical UUID `finding_ref`, which must belong to that frozen selection.
Detail returns only finite type/status/severity metadata. Evidence retains a
stable evidence UUID, publication state/digest, the artifact's original run,
the selected occurrence runs and a safe payload of at most 24 KiB. Historical
artifact provenance does not become a new verification result.

`ready` requires every selected finding to have exactly one assessment citing
its own ready evidence. Truncated selections, a source accepted as
`run_started`, or unavailable/insufficient evidence require an incomplete
outcome. Settling that source run later does not upgrade the same frozen
snapshot. Zero selected findings is valid. Partial results still cannot cite
foreign findings, evidence from another finding or invented references.
Active construction adds journal-bound attempt tools and factual reference
validation; read-only construction grants no reproduction authority.

### Implemented attempt bookkeeping (8.2)

`contract.AttemptStore` persists task-owned attempt history independently from
the mutable manual `findings.reproduce_*` projection. The trusted TaskService
Reserve/Get/List/Wait/Claim/Cancel/Complete commands expose no role tools or HTTP
runner. `reserved` ledger entries are invisible to the existing manual worker.

One transaction records the attempt together with its `reproduce` Action and
`reproduction` Resource. Immutable ownership includes task, plan version, step,
delegation, action and request key. Sources pin the 8.1 snapshot ID/digest,
evidence, finding, campaign, selected occurrence run and historical artifact
ID/run/digest. New reservations require known historical run provenance; older
evidence with an unknown artifact run stays readable but cannot be reserved.
New reservations also pin `artifact_size_bytes` from the same evidence and
require a known size of 1..4 MiB.
Request receipts are checked before expiry, Stop or current-plan checks, so
retries return the first identity and changed parameters conflict.

Epoch and a single claim token fence later mutations. A new claim requires its
exact live Triage delegation and current plan. Execution state, detector verdict
and completion reason are separate; cancellation or interruption retains an
unknown verdict. Cancelling a reservation closes its bookkeeping; cancelling a
claimed entry records a monotonic request and requires separate settlement.
Waiting is bounded Go observation and cancelling the observer changes no record.

Up to 32 attempts per task prepay 32 KiB each, including at most 24 KiB of
terminal result. SQL protects identity and terminal immutability. Finding/run/
campaign deletion cannot cascade into this journal; explicit task disposal can.
Manual and task admission share quota-first Read Committed locking and reject
each other's occupied finding slot. Existing manual responses are unchanged and
lost manual generations are not reconstructed as history.

Nonterminal ledger entries independently block Finalize and compaction, even
when generic task links are inconsistent. Stop first commits its independent
latch and then attempts bounded bookkeeping cleanup. The owned lifecycle below
observes/drains actual running work; startup closes uncertain claims as interrupted
without dispatch and never infers quiescence from metadata alone.

### Implemented permission, budget and Stop guards (8.3.1)

`BindReproductionTraffic(ctx, taskID, attemptID, claimID, credentialRefs)` is a
trusted application capability returning a service-owned context and an
idempotent release function. It starts no executor and advertises no role tool.
Only the exact current `running` claim of a live Triage delegation/current plan
can bind. Frozen and currently approved policies must both permit
`reproduce_finding`. Each send rechecks those tool grants and the final request's
origin/path/method/credential destinations, including redirects and retries.
Ordinary `BindTraffic` still rejects reproduction resources.

Attempt admission uses the existing task traffic lane and target budget shared
with Fuzzer. `BudgetRequest.ClaimID` is required for reproduction and forbidden
for run/model permits. Under the existing task/control transaction locks, SQL
revalidates the exact ledger claim, owner/epoch/plan/step/delegation/action/
resource/occurrence and absence of cancellation before incrementing usage.
The optional empty claim preserves older run/model receipt fingerprints.
Previously committed permits can be observed again with `Fresh=false`; they
never authorize another send. The permit commit orders a send against Stop,
cancellation and policy revision changes; an earlier admitted effect cannot be
undone by a later cancellation.

Attempt cancellation synchronously cancels its local binding. An authorized
cancellation with an uncertain write acknowledgement also fences local I/O and
rebinding, even when a read still sees the earlier ledger. An unconfirmed Stop
write cancels local task I/O and fences new roots without returning
`StopResult.Accepted=true`. A committed Stop cancels the task before optional
journal repair. Observer cancellation changes neither accepted execution nor
its journal. Both root and individual cancellation reach response-body reads.

A binding is counted in service drain until its owner explicitly releases it;
Finalize also rejects an active binding independently from terminal metadata.
Release never manufactures a terminal attempt result. Spent bindings cannot
rebind while the journal is unresolved; their bounded registry (4096 slots)
reclaims a slot only after both release and observed durable terminal state.
An uncertain HTTP budget reservation or failed settlement retains conservative
accounting, cancels task I/O and locally fences new work until runtime recovery.
An unacknowledged reservation is never retried as a new send.

Trusted guard rejection/cancellation is a typed `traffic.HTTPGuardError` and
propagates as a session execution error. Target transport failures/client
timeouts retain their observation semantics. An incomplete denied send cannot
become a successful negative reproduction observation.

These guards compose with the attempt lifecycle and active Triage tools below;
they do not independently schedule reproduction or change artifact capture.

### Isolated artifact identity verification (8.3.2.1)

`operations.FindingService.VerifyFindingArtifact` checks explicit expected
artifact/finding/campaign/historical-run IDs, positive size (at most 4 MiB) and
SHA-256 against one finding, one READY publication receipt and one confined
verified file read. A bounded strict identity envelope checks schema 2 and the
same source IDs. It returns metadata only, not private bytes or a runnable input.
The API is not exposed to roles, REST/MCP or the task execution path. It performs
no source selection, attempt mutation or execution, and its result is not a task
authorization or future-availability guarantee. Immutable input preparation and
runner delivery use the separate contracts below; evidence/attempt sources also
pin the verified size. See [finding evidence](finding-evidence.md#strict-artifact-integrity-verification-8321).

### Immutable artifact size metadata (8.3.2.2)

New `TriageFindingEvidence` and `AttemptSource` use optional
`artifact_size_bytes`. Zero/omission preserves legacy "unknown size"; negative
values and values above 4 MiB are invalid. Evidence capture sets a positive size
only after checking the exact nonempty finding/artifact/historical-run identities
and strict envelope against the same verified file bytes used for the safe
projection. It performs no second finding, receipt or file read. CLI copies the
size only with matching receipt/provenance; older permissive evidence remains
readable with zero. Existing immutable snapshots are never recaptured to fill it.

Application and SQL admission require a positive bounded size equal to the
selected frozen evidence. Missing size cannot be supplied from a live artifact.
The immutable source comparison/SQL trigger protects the field without a new
migration. Optional zero serialization preserves old source JSON and command
fingerprints: receipt lookup still precedes new admission checks. Old history
remains readable and supports Cancel/Complete/recovery without adding the field.
Changing a retry to include a size changes its semantics and conflicts.

The size field is safe metadata, not an execution binding or grant of authority.
It retains no raw input and starts no claim, runner, role tool or target request.

### Journal-bound artifact metadata observation (8.3.2.3)

The private CLI `attemptArtifactVerifier` defines a metadata-only observation
through two narrow read ports; it is not retained by the composed runtime or
required by active Triage's prepared-input path. `Verify(ctx, taskID, attemptID)`
accepts only canonical journal identities. TaskService checks historical action/delegation/
resource ownership; the adapter also checks the returned attempt ID and task
owner before any artifact read. It copies `AttemptSource` and derives all six
expected artifact fields from that copy, using `ArtifactRunID`, never
`OccurrenceRunID`. No caller-supplied source, path or live metadata can replace it.

Zero size or absent historical run returns `ErrExecutionInputsUnavailable`
without reading the artifact. Malformed source IDs/digest or an out-of-bounds
size returns `ErrPermission`. The metadata response must match every expected
field and schema 2; nil, mismatching output or artifact verification failure
returns `ErrExecutionInputsUnavailable`. Cancellation/deadline remain
recognizable. Journal failures preserve known read categories with fixed text;
unknown journal failures return `ErrRoleUnavailable`. Private wrapped error
text is discarded and partial results are never returned.

This is fresh local observation of immutable historical expectations, including
after Stop or terminal completion; it is not execution authorization. It neither
requires a live claim/snapshot nor changes a task, attempt, source, budget or
verification status. Each call reads again; success retains no bytes and gives
no future availability guarantee. No role tool, public route, runner or automatic
dispatch is installed.

### Private immutable input preparation (8.3.2.4)

`FindingService.PrepareFindingArtifact` and the older metadata verifier share
one private bounded read of finding, READY receipt and exact verified bytes.
Scalar finding identity/type is copied before the receipt lookup. Preparation
never calls Verify followed by another file read. Existing metadata verification
remains envelope-only; strict content validation is confined to the new method.

Preparation requires exact nonnull root fields for schema/identities, target,
criterion, session, decimal-string int64 seed and matched index. Typed decoding
rejects unknown fields. A bounded token pass rejects duplicate and Unicode
case-colliding object keys, trailing documents, depth above 32 and over 32,768
nodes. Mandatory root keys use exact names; optional singleton field casing
follows Go's typed JSON decoder. No field or missing provenance is synthesized.

The copied finding type must match the payload criterion. Base URL syntax is
HTTP(S), with a host and no userinfo, query, fragment or opaque URL. Each supplied
session has 1..1024 entries, with at most 4096 across candidate, controls, ML
and retained minimization originals. Request bodies cannot be truncated;
request/response base64, supplied recording metadata, matched/sequence indices,
optional timeout and extraction rules are validated. Probe request values are
preserved; preparation does not normalize them or apply a task scope policy.
Detector-specific comparison/prefix checks and execution eligibility remain
separate from this structural contract.

`PreparedFindingArtifact` stores the exact original bytes in a private immutable
string. Its public API has no bytes/payload/path accessor; Metadata returns a
value copy, JSON emits metadata, and all ordinary fmt verbs redact content.
The object survives edits/deletion of the source and is held only by its caller,
without a global cache, durable private snapshot or promise of later authority.

CLI's private `attemptArtifactPreparer` reuses the exact historical journal
owner/source checks from 8.3.2.3 and accepts only task/attempt IDs. It calls the
preparation port once, checks every returned metadata field, and seals the owned
attempt identity with the opaque input. Its wrapper also exposes metadata only.
Error/cancellation categories match the metadata adapter; content errors in
operations use fixed `INVALID_ARTIFACT_INPUT` without raw error text. Historical
preparation after Stop remains observation. Preparation itself grants no claim,
budget change, runner, role tool, public route or target effect.

### Prepared input delivery to the existing evaluator (8.3.2.5)

The AttemptHost preparation port validates the sealed input against the exact
running claim. CLI re-reads only the attempt journal to check task and attempt
ownership, claim, cancellation, all six artifact fields and the saved count.
It supplies a short-lived runner to TaskService. `BindReproductionTraffic`
revalidates current owner, epoch, plan and policy before the runner consumes the
input. The binding owns cancellation and drain until execution and settlement
finish. Observer cancellation after binding leaves accepted work running. A
spent claim remains fenced by the binding. The runner consumes the sealed bytes
without reopening a file, finding or receipt.

`FindingService.ReproducePrepared` defines a narrow runner port consuming
`model.ArtifactPayload` and returning `model.ReproductionResult`. It requires
a complete HTTPGuard (Context, Lane, Check, Admit, CheckRedirect), joins that
root and application shutdown, and decodes an independent strict typed payload
from the sealed bytes for each invocation. The opaque input still exposes no
raw getter. Error responses discard raw text; typed admission causes remain
recognizable with errors.Is for the task owner. ML pause remains effective.

`Engine.RunPreparedReproduction` uses the same post-load evaluator as manual
reproduction, with per-call state and the configured client/response budget.
It requires complete admission and valid identities; it has no source storage
or artifact reads. Global admission uses the process controller together with
the task lane, without reading mutable campaign settings/statistics. A private
per-call guard copy retains the original denial even if it also cancels the
root. Denial/cancellation is an execution failure, not a negative observation.
Admission and active-call registration are serialized with Engine.StopAll;
shutdown cancels these calls and drains them before closing the shared client.

The prepared path supports 3..20 comparison runs. Existing evaluators clamp
smaller counts to three; this path rejects 1/2 explicitly before effects rather
than exceeding the saved count. Historical attempt bookkeeping remains 1..20;
active role admission selects 3..20. Manual behavior is unchanged.

The runner projects bounded evaluator measurements into the task result
contract. AttemptHost owns orchestration and TaskService owns durable
settlement. Manual reproduction state is separate.

### Composed input-delivery verification (8.3.2.6)

Controlled CLI tests compose SQL ownership/budgets, permissions, single-read
artifact preparation and Engine. They cover exact accounting, claim reuse/recovery,
frozen bytes, scope revocation and CancelAttempt/Stop/shutdown drain. Their model
fixtures and target transport do not establish real-model or external-target
acceptance.

### Trusted execution-result settlement (8.3.3)

AttemptHost passes the sealed-input runner to
`TaskService.ExecuteReproductionAttempt`. TaskService owns the traffic binding
through execution and terminal persistence. Its private counted control lease
permits bounded completion during shutdown, independently of observer
cancellation.

CLI projects the evaluator's finite verdicts: confirmed becomes reproduced,
not_reproduced remains unchanged, and unstable_control/baseline_server_error/
comparison_limit become inconclusive with that exact optional `detector_reason`.
The shared validator permits this field only for completed/inconclusive and those
three values; omission preserves historical JSON and command fingerprints.
Counts, status, duration, digest, finite sample tokens and total size are checked;
samples and Matched pointers are copied. The ML path may legitimately omit samples.
No HTTP content or arbitrary error text enters the journal.

The existing exact-claim transaction commits attempt result and task action/
resource links together. Execution errors save failed/unknown with fixed codes;
Cancel/Stop/runtime cancellation observed on return saves cancelled/unknown.
Partial error measurements are unavailable from the existing runner and are not
invented; SQL budget usage still retains actual sends. Fully obtained facts may
commit completed after later cancellation intent; CancelRequested remains monotonic.

One deterministic attempt/claim completion key and unchanged facts survive at
most five metadata retries within a five-second cleanup deadline. Neither CAS
nor lost acknowledgement reruns the consumer. An exact terminal retry observes
the saved record. Unconfirmed persistence locally fences the task and returns
ErrInterrupted, without manufacturing a different factual failure or another send.
The active binding remains counted through acknowledgement/reconciliation.

Rejections before binding leave the existing claim unresolved. Startup recovery
preserves completed history and interrupts old unresolved claims without replay.
AttemptHost and active Triage below own orchestration and uncertainty handling.

### Owned attempt lifecycle and reconciliation (8.3.4)

The private AttemptHost.Start schedules only an existing reservation. TaskService
registers/counts its owner before claim/preparation; duplicate requests observe
the same journal identity. The owner preselects a random nonce before claim and
requires that exact persisted nonce after uncertain acknowledgement. A running/
unknown orphan is reconciled without invoking preparation or an evaluator.
Get/Wait remain durable observations; observer cancellation does not cancel an
accepted lifecycle. Constructing the host starts no work; active Triage invokes
it through the scoped tools below.

CLI supplies a narrow Prepare port returning a short-lived opaque-input runner
closure. No model/operations/engine dependency enters autopilot. Cancel reaches
preparation before any traffic binding. Stop/shutdown cancel owned work and drain
through actual I/O exit and bounded metadata cleanup; a late prepared runner
cannot execute. Raw claim/bind attempts cannot compete with the registered owner.

Failed persistence retains only copied bounded facts and exact claim/state.
ReconcileReproductionAttempt fences Bind/Start registration under the shared
mutex, requires quiescent work, then repeats metadata settlement only. An active
owner may perform its own reconciliation solely in settling phase with both its
private lifecycle token and counted control lease. Known facts are published
before that phase; outside reconciliation cannot win with a weaker unknown result.
Matching committed facts release pending metadata/tombstones, while conflicting
terminal facts remain immutable. Without retained facts, old claimed work becomes
interrupted/unknown or cancelled/unknown on durable cancellation/Stop; unclaimed
reservations close without a new claim. No result is reconstructed from new HTTP.

Host admission bounds active lifecycles plus retained results to 128; retained
results individually satisfy the 24 KiB contract. No opaque input/runner is stored
in retained metadata. Reconciliation never clears the task-wide trafficFaults
fence or changes budget usage/outstanding permits. A resolved attempt alone does
not prove another uncertain operation safe. Startup recovery keeps its existing
no-replay behavior, preserves completed history and interrupts old unresolved
claims. Process-local retained facts do not survive a restart. Active Triage
reuses this lifecycle rather than introducing another execution queue.

### Active Triage role tools (8.3.5)

Active construction adds reproduce_finding/get_reproduction_attempt/
wait_reproduction_attempt/stop_reproduction to the three evidence reads. SDK
groups are remote-read/remote-write; exact tool names and invocation permissions
remain authoritative. Read-only construction still supplies three reads.

Production AttemptHost has an optional private credential resolver. The winning
worker calls it once after exact claim and before preparation, copies its result
locally and retains the original Start request identity for retries. CLI selects
only the owned occurrence Fuzzer source and intersects its frozen credential
ceiling with accepted Triage/current policies. Artifact discovery-run provenance
cannot import credential authority from another run. Explicit caller refs cannot
override a configured resolver; model inputs/tools and the immutable attempt
ledger gain no credential authority. Per-send URL/header/destination/Stop/budget
checks remain authoritative, including later revocation.

reproduce_finding requires finding_ref, selected occurrence run_ref and runs
3..20. Server Source comes from the first published triage_evidence snapshot,
never a recapture or model-supplied artifact/path/URL/digest/credentials/claim.
One command identity per delegation/finding/occurrence observes the original
receipt on retries; changed runs conflict. The first reservation still allocates
its own durable action/request identities. CAS retries metadata only; failed
acknowledgement always gets an exact receipt observation before retry.

Other tools accept attempt_ref; wait optionally accepts wait_ms 0..5000.
Attempts match exact task/plan/step/delegation and immutable Source, including
historical artifact run distinct from occurrence run. Tool DTOs expose refs,
state, cancellation intent and bounded journal measurements, never claim/epoch/
request keys or HTTP bytes. Tool cancellation, task Stop and cleanup share a key.

Results list every owned attempt and its finding/evidence. Journal Source and
frozen evidence must agree. Ready requires completed reproduced/not_reproduced,
actual owner/traffic exit and no pending acknowledgement; other observations
require partial/needs_input. Zero attempts remain valid for evidence-only review.
Prose cannot change formal status or create a detector verdict.

Noncompleted role cleanup cancels only owned accepted work, waits actual I/O and
settlement exit and reconciles metadata without Start. A timeout retains unknown
resources/CleanupPending. An orphan with unreadable accepted input can still be interrupted using its persisted delegation/dispatch identity. Only the private admitted cleanup lease may cancel existing Triage attempts by task/plan/step/delegation metadata without parsing that input; tools and result validation still require its exact identity/hash and decoded contents. Unreadable input is never executed, repaired or replaced during reconciliation. No migration or public transport is added.
Construction starts no task/model/target operation.

### Whole-role Triage acceptance (8.4)

Controlled tests compose native Planner/RoleFactory/Triage with SQL, evidence
capture, immutable artifacts, AttemptHost and Engine. Model replies, target
transport and the selected completed Fuzzer result are fixtures. Real-model
quality and public-product acceptance remain separate gates.
Checks cover conclusive and partial results, original artifact versus occurrence
run, exact ownership, all attempt references, repeated observations without new
effects, one evidence snapshot, exact model/target accounting, premature ready,
model failure, concurrent model/HTTP Stop and shared target-budget exhaustion.
Actual response-reader exit gates cleanup completion; late replies cannot undo Stop.

Claim/result writes can advance the aggregate revision while another lane
admits inference or HTTP. Both admission paths retry only confirmed conflicts,
at most five reservations with one permit ID and a fresh task read each time.
HTTP retries recheck frozen/current scope and authority. Unknown acknowledgements,
non-fresh permits and non-conflict errors never cause a retry or authorize an
effect; settlement and inference/transport are not repeated by this loop.

### Implemented Reporter and report publication (9)

The application lifecycle is explicit:

```text
completed Planner turn / quiescent owned work
  -> CaptureTaskReportSource(taskID, stableSourceID, trusted capture ports)
  -> prepare Reporter plan with that existing owned report snapshot
  -> native Planner -> RoleFactory -> Reporter -> committed child result
  -> PublishTaskReport(taskID, sourceRef, optional Reporter delegation ref)
  -> separate Finalize(state, reportRef)
```

Capture/publication/finalization are trusted application methods, not Reporter
tools. Runtime construction retains their ports and dispatches nothing.
Workspace invokes this sequence through explicit public user commands.
Capture requires no running Planner turn, child, pending Fuzzer observation,
active/unknown resource, attempt or outstanding budget permit.

Source storage kind `report` contains JSON `task_report_source`, schema 1. It
fixes goal/history, input identity/SHA, known policy snapshots and ordered approved
`ConstraintHistory`, exact task-owned runs, safe findings/evidence, step results
and immutable attempt results. Old documents retain only known constraint refs;
history is never invented. Missing input, run, scope or evidence remains an
explicit gap. Run sources are owned exact run IDs, not current campaign totals.
The report-specific `ReportRunFindingRefs` reads persisted occurrences without
requiring a current finding row; deleted details become unavailable evidence.
Counters distinguish unique findings, finding–run associations and raw run counts.

An empty accepted finding list omits both finding-specific readers from the
native catalog. Report/step readers and native finish remain. The summary still
retains manifest completeness, count exactness and gaps, including incomplete
empty sources; no automatic ready outcome or fabricated finding is introduced.

Reporter requires exactly one source, revalidates its provenance before dispatch
and reads only those retained bytes afterward. Its exact tool surface is:

| Tool | Accepted arguments | Returned projection |
|------|--------------------|---------------------|
| `get_task_report_input` | Optional `offset` (0–10,000), `limit` (1–50, default 20) | Bounded source summary, completeness/count flags, finding page and step refs |
| `get_step_result` | `step_id` | Captured owned step metadata and available retained result |
| `get_finding_detail` | `finding_ref`, optional `attempt_offset` (0–32), `attempt_limit` (1–4, default 1) | Metadata, exact captured run statistics, bounded attempt page/total and next offset |
| `get_finding_evidence` | `finding_ref` | Captured evidence identity/state and bounded safe payload |

Every invocation checks strict arguments, persisted binding, selected membership,
current permissions and the exact policy tool name. Reporter has remote-read
authority only. Attempt projections expose recorded results and source identity/
digest/availability; they omit claim IDs, command keys and private execution bytes.
`priority_finding_ids` and recommendation finding IDs must be source members.
Recommendations retain the finite categories in the role schema. Prose and
priorities do not alter detector facts, severity, historical status or coverage.

Reporter outcome describes completion of its assigned report, separately from
task finalization. The source summary's state and plan version retain their
capture-time meaning, including `running`; read-tool descriptions and the
embedded profile explain that distinction without rewriting those fields.
After the observations required for the reporting objective, a complete exact
zero-findings snapshot supports a `ready` report with empty priority and
recommendation arrays. No findings, no active runs or out-of-scope checks alone
do not create a missing requirement. Factual coverage limits remain visible;
missing, unread or omitted essential source data requires `partial`, and an
unresolved essential reporting requirement requires `needs_input` with a concrete
question. Native result validation preserves those declared outcomes. The host
still decides task completion from goal obligations and retained facts.

Reporter `get_step_result` returns the captured flat step object unchanged when
it fits 32 KiB. An oversized result uses the same flat step metadata with
`result: null`, `data_omitted: true` and its retained summary when that also fits;
the summary may be omitted if required to fit, and an oversized minimal metadata
projection still fails. The omitted data is not a complete factual result.
This presentation fallback never changes the immutable report source or saved
role result. Planner's separate reader uses its existing `observation`/`result`
envelope with the same explicit omission signal.

Source limits are 10,000 findings, 256 KiB aggregate safe evidence and 4 MiB
serialized bytes. Oversized policy and step-result payloads are removed with
explicit gaps; an oversized full finding manifest becomes unavailable. A bounded
mandatory summary remains saved. `ManifestComplete` and `CountsExact` distinguish
complete data from unavailable manifests/lower-bound counts, in tools and rendered
output. `TaskReportManifest` returns every finding in stable order after any
priority subset, in pages of at most 50. An unavailable full manifest or oversized
optional export returns `ErrLimit` rather than a misleading empty/partial export.
Manifest pages retain finding/run/evidence references and classification but
omit the full evidence body (`evidence: null` on the public JSON boundary).
The bounded export retains the immutable source, including its safe evidence;
comparing a manifest page with an export must account for that projection.
HTML templates and JSON encoding escape all model/user text.

`PublishTaskReport` consumes a committed valid Reporter result or produces a
factual fallback for model/role failure; it never invokes inference. `needs_input`
questions remain stored, separately from the earlier fact cut. New user answers/
guidance invalidate source freshness; unanswered questions prevent completion.
The final output also retains Reporter status, pending step metadata and open
questions at the later cutoff. Question text is capped at 16 KiB of encoded JSON;
the complete count and references remain, with `question_output_limit` when
needed. Full question text stays in task history. Neither a model failure nor
this presentation bound removes an unfinished obligation.

The final snapshot has storage/JSON kind `task_report`. Before publishing it,
TaskService commits immutable `ReportSeal{SourceRef, ReportRef, Body}` with exact
JSON bytes at most 128 KiB in prepaid control headroom. Final accounting is a
later cut and includes settled Reporter/Planner calls. Under shared task/quota
locks SQL compares actual target/model/input/output counters and rejects the
first seal with outstanding permits/attempts. A committed seal cannot be changed
or removed; new target/model admissions and fresh attempt writes are fenced.
Retries observe/re-publish the same bytes without model or target dispatch.

Within the existing 64-snapshot bound, admission reserves 56 ordinary slots,
four `report` source slots and four `task_report` slots. Source metadata with
matching task/source identity is allowed after Stop; final output after Stop or
terminal state must exactly match its seal. Independent global storage quotas
can still reject a new snapshot; the accepted seal keeps the retryable result.
No schema migration is needed.

Only separate `Finalize` changes the task to a terminal state. `completed`
requires the saved sealed report, started task, actual valid ready required
steps, at least one non-Reporter goal obligation, coverage after goal revisions,
complete/exact source, no unanswered question/blocking gap and no active/unknown
owned work. Unfinished optional steps are advisory; Reporter finish or successful
report persistence alone never completes the goal. Stop always fences a late
successful status. Component/native-SDK/SQL checks use controlled model replies;
public-product and selected-model acceptance require separate verification.

New Workspace publication sets the sealed `reporter_required` policy: only
grounded committed ready Reporter advice permits task completion. Missing,
partial or failed advice retains factual fallback output with ineligible
completion. Reporting-purpose `finish` is unavailable before the exact target
delegation settles and is checked again at accepted interaction completion.
Legacy advisory seals retain their exact bytes/policy during repair. The
standalone trusted publication method still supports its explicit advisory mode.
See [ADR-008](../decisions/008-host-verified-reporting-completion.md).

Continuation records participate in report fact identity. Every original step,
run, finding, attempt and cost remains in the source; steps expose their direct
`continued_by_step_id` separately from user goal supersession. `gaps` retains all
limits; host-derived `blocking_gaps` and `historical_gaps` distinguish known
recovered history. Legacy sources without that provenance remain conservative.
Only a validated continuation chain ending in committed typed ready can cover
unfinished predecessor steps, a known pre-run draft, a known stopped/failed run
or a settled inconclusive attempt. Missing existing runs/manifests, inexact
counts, missing evidence, unknown work and current gaps remain blocking even if
the same code also occurs in recovered history. Historical runs/findings are
never removed to obtain completion.

### Public workspace boundary (10)

Public DTOs live in `contract/workspace.go` and `contract/workspace_execution.go`
and deliberately omit private task authority. Ordinary API commands require a
canonical UUID `Idempotency-Key`; repeat an
unknown outcome with the original body/key. Start binds expected revision, plan
version and constraints ref; Stop binds task ID/key without a Start receipt.
Configuration persists a stable policy and inventory and recovers the original
private capture after an acknowledgement loss. No model tool can configure scope
or approve Start. Model availability is resolved at execution, so Create receipt
recovery does not depend on a backend still being enabled.

`Planner.Submit` acknowledges a persisted turn/claim while TaskService owns the
work. The bounded Workspace runner uses meaningful domain progress between
interactions; status polling is not model progress. At quiescence it prepares
the report source and Reporter plan, invokes native Planner/RoleFactory, publishes
saved advice or factual fallback, then separately finalizes. Questions pause it;
Stop permits factual cancellation reporting only after actual cleanup. Restart,
GET and reconnect never dispatch accepted work again.

Explicit Resume is separate from a new Start and from retrying unknown acceptance.
Its keyless request names the accepted Start reference, public runtime instance,
execution revision and expected task revision. The optional snapshot `execution`
reports running/paused orchestration independently of task state and event/budget
revisions; only a proven recoverable checkpoint supplies `recovery.start_ref`.
Resume redelivers the latest accepted user wakeup under the original approval and
returns its original Start receipt. The current accepted delivery generation is
idempotent; a superseded generation conflicts, and a fresh failure requires a new
explicit action. Private checkpoint identities and original approval metadata stay
inside the task aggregate. The existing exact-key Start retry remains compatible.
No generic command body is persisted in browser storage, and no observation
triggers recovery. Unknown effects, Stop, unanswered questions and ownership guards
remain authoritative.

Snapshot/replay/watermark share one task read. Expired/future cursors reset to an
authoritative snapshot; Stop latch changes are observable without a new event.
Workspace snapshots also expose required `budget_revision:int64`, independent of
`task.revision` and `watermark`. It versions the joined budget ledger's model/target
usage, including legitimate decreases on refund/settlement. Legacy or absent
ledger versions are zero; committed ledger writes advance the version, while
idempotent retries do not. Task-owned child-launch/replan counters remain governed
by the task document revision.
Public reports/manifest/export and attempt details retain exact task ownership.
The React workspace separates receipt/state/freshness and retains unknown command
keys in memory for explicit retry.
An accepted Create exposes an explicit new-task action. It clears only the exact
observed accepted creation attempt when no delivery is in flight; the next submit
uses a new key, even for identical input. Pending/unknown attempts and stale
callbacks cannot be cleared by this action. Returning to the form never submits
work. An unsent changed creation form warns before departure; navigation after
acknowledged creation does not warn.
The role details and role list read the same public snapshot.
Role identity, model text and mascot artwork are presentation data. Header
activity and role portraits follow the [frontend presentation rules](../architecture/frontend.md#observed-activity-and-role-portraits).
Execution authority stays with the host.
Only actual saved child/turn/resource states determine work, idle, ready, partial,
needs_input, unknown and Stop/draining labels. Current-plan uncontinued steps
determine readiness; older cleanup remains authoritative for presentation.
Manual inspection pins a role within the current task and returns to automatic
following only by an explicit local button. It does not dispatch, poll or alter
permissions. Retained summaries are escaped JSX; a prior result is identified as
history and cannot mark new pending work complete. UUID-sorted delegations never
establish recency. Ambiguous retained-result order remains explicit.

## `delegate_role`

### User-approved continuation of a required analysis child

`POST /api/v1/autopilot/tasks/:id/steps/:step/continue` is a trusted user
command, never a Planner/child tool. It accepts `expected_revision`, the exact
`delegation_id`, ordered `answer_ids` and `acknowledge_previous_effects`, with the
ordinary Idempotency-Key. Question messages created by a child carry optional
`origin_delegation_id`; answers keep their exact existing question references.
No ownership is inferred from matching question text.

For typed plans, answering a required Recon/Fuzzer/Triage child keeps the task
WaitingUser for explicit continuation. Answers need not already be Applied:
the next ordinary Planner decision acknowledges its exact message batch. A
Planner question uses its existing answer flow. Legacy untyped plans/questions
remain readable with their previous behavior; unavailable origin/binding data
does not manufacture a continuation.

Admission checks current ownership, revision, Start, policy, goal, deadline,
budgets, exact answered question provenance and actual collector/resource
quiescence. Known prior effects require the explicit user acknowledgement;
unknown effects, active work and pending cleanup cannot be waived. One CAS
retains a StepContinuation and accepts a host-cloned pending descendant graph
under unused issued IDs. Only internal dependency/result references change;
roles, objectives, Required flags, sources, external dependencies and completion
conditions stay fixed. Accepted descendants cannot be cloned. Every predecessor
remains immutable history, including its original claim/result/effects.

The private replacement proof admits only the explicitly authorized graph.
Ordinary model proposals retain the existing no-cloning/required-obligation
checks. Mappings bind exact accepted earlier/new plans, first appearance of new
IDs, question/answer refs and the original receipt sequence. Repeating a command
or choosing another key observes the same successor rather than branching or
spending another replan. Shared capacities and time limits are not reset.

Fresh child input may contain host-sealed `continuation` with its record ID,
`predecessor_step_id`, `question_delegation_id` and exact `clarifications`
(`origin_delegation_id`, `question_id`, `answer_id`, `question`, `answer`). This
is optional for legacy inputs and is part of Execution.InputSHA256 when present.
It is not a new input source or execution authority. The bounded aggregate is
checked before plan commit and never silently truncated. Old task-private model
context is not resumed.

Public steps may expose `continued_by_step_id` and an advisory `continuation`
option with exact question/answer IDs, affected step count, effect-ack requirement,
Ready and a closed blocker. Actual command admission always rechecks authority.
The original obligation is covered only by a verified forward chain ending in
a committed typed ready child. Reports preserve historical statuses/work while
distinguishing recovered known history from current blockers. GoalVersion does
not change and model output cannot release an obligation. See
[ADR-007](../decisions/007-user-approved-step-continuation.md).

Model arguments contain exactly:

```json
{"plan_version": 1, "step_id": "22222222-2222-4222-8222-222222222222"}
```

Task identity comes from trusted execution context. The server loads the step,
role, resolved inputs, constraints, profile and allowed tools. It verifies the
current plan/dependencies, root cancellation, budget, runtime owner and absence
of another active child. Invalid requests do not launch an agent.

After acceptance, a fresh Executor and ContextWindow run through SDK
`RunSubAgent`. Exactly one collector consumes its single-result channel;
duplicate callers wait on persisted delegation state rather than competing to
read that channel. An SDK completion event precedes host validation and is not
published as a completed FFUUZZ step.

The observation envelope contains `delegation_id`, `step_id`, `role_id`,
`status`, `summary`, nullable `result_ref`, `limitations` and nullable `error`.
Status is `completed`, `partial`, `needs_input`, `failed`, `cancelled` or
`interrupted`. Server metadata records accepted plan/profile/input identities.
When present, `error` contains a safe `code`, bounded `message` and `retryable`
boolean. The boolean indicates whether reconciliation/operator action could
permit a later retry; it never authorizes automatic duplicate execution.

- Before acceptance, invalid/stale/unauthorized calls return tool `IsError` and
  a bounded application category, without an external effect.
- After acceptance, a child's partial/failed result is a normal delegation
  envelope for Planner to assess. It is not a fresh permission to rerun it.
- A required dependency unlocks its dependent step only after `completed`.
  A `partial` result remains readable through `get_step_result`; Planner must
  explain the remaining gap and propose a valid replan or ask the user.
- Duplicate identical requests observe the same delegation/result. Reusing an
  identity with changed semantics fails with an identity conflict.
- Root cancellation retains context cancellation identity. Public errors omit
  SDK, provider, SQL, credentials and filesystem details.
- If a child fails with owned active work, v1 performs deterministic cleanup and
  reconciliation. Resource ownership survives the child. Planner may choose
  later steps after the resources are resolved; a child failure need not fail
  the entire task.

Target application error categories are `INVALID_ARGUMENT`, `STALE_PLAN`,
`STEP_NOT_READY`, `PERMISSION_DENIED`, `IDENTITY_CONFLICT`, `RESOURCE_CONFLICT`,
`BUDGET_EXHAUSTED`, `BACKEND_UNAVAILABLE`, `INPUTS_UNAVAILABLE`, `INVALID_ROLE_RESULT`,
`OPERATION_FAILED` and `INTERRUPTED`. These are semantic categories, not newly
registered REST codes. Later transport mappings preserve existing safe `LLM_*`
categories and `errors.Is` cancellation/deadline behavior.

## Tool capabilities

Names below define the v1 agent-facing capability vocabulary supplied by the
application adapters. Actual advertisement depends on the trusted task phase,
role construction and accepted source; invocation still requires current
permissions. The table is not a grant of every tool present in FFUUZZ or sp4rk.

| Role | Allowed target tools |
|------|----------------------|
| Planner | `get_task_context`, `inspect_inputs`, `ask_user`, `propose_plan`, `delegate_role`, `get_step_result`, `request_task_stop` |
| Recon | `inspect_inputs`, `get_endpoint_tree` |
| Fuzzer | `get_mutation_catalog`, `validate_campaign_draft`, `create_campaign`, `start_campaign`, `get_campaign_status`, `get_campaign_run`, `wait_campaign_run`, `list_findings`, `stop_campaign` |
| Triage | `list_findings`, `get_finding_detail`, `get_finding_evidence`, `reproduce_finding`, `get_reproduction_attempt`, `wait_reproduction_attempt`, `stop_reproduction` |
| Reporter | `get_task_report_input`, `get_step_result`; `get_finding_detail`, `get_finding_evidence` only when its accepted source has findings |

Observation tools such as existing operation status/progress may be reused only
through task-scoped capabilities. Go wait adapters observe preparation and exact
resources without an LLM polling loop. Reporter detail reads are bound to its
snapshot; newer live data never silently replaces snapshot evidence.

The four trusted `AGENT.md` files are embedded with the binary. Their strict
loader rejects unknown metadata, duplicate keys, aliases/anchors, additional
YAML documents, model/skills overrides, redelegation and a step cap outside
1–12. Profiles use native sp4rk groups: `read-only` for Recon/Reporter,
`remote-read,remote-write` for Fuzzer and Triage.
Groups alone are insufficient: host exact allowlists, argument validation and
task permissions remain authoritative. Profile parse errors fail closed using
`ToolPreferenceWithError()`. Discovery never scans ambient user directories.
Profile model is inherited from the selected immutable task backend; the model
cannot choose another one. Triage attempt tools require explicit active
construction and both frozen/current tool grants.

## Action acceptance and resource controls

Before effects, the server commits Action identity, stable operation request key
and task/resource ownership. `tool_call_id` or a hash of arguments alone is not
an action identity. Observation request cancellation does not cancel accepted
work. An unknown outcome keeps the original identity and fences dependent work
until reconciliation; it never allocates a new retry key automatically.

Start names the exact displayed plan/constraints version and uses an idempotency
key. Stop addresses the task itself, so it can fence a late Start even while the
browser has no receipt/run ID. Current runtime owner/epoch and task revision
fence dispatch and commits. Retention/row/byte quotas apply to task data too;
bounded journals and input snapshots have explicit expiry/cleanup policies.

Triage cannot commandeer or cancel an existing manual reproduction. A conflict
is explicit. Task-owned attempts must have immutable terminal history and claim/
per-send fences before active reproduction is enabled.

## Scope and shared budgets

Constraints bind exact origin (`scheme`, host, port), segment-aware allowed
paths, methods, exclusions, credential destinations and redirect behavior.
Exclusions take precedence. Every actual request is checked after substitutions;
baseline, login/setup, controls, redirects, minimization, verification and hidden
retries share task admission. Expansion requires explicit user approval of a new
constraints version. Narrowing affects new sends of existing work; expansion
does not retarget an already frozen campaign.

Implemented policy snapshots require `schema_version:1`, `targets` entries
(`origin`, `allow_paths`, `exclude_paths`, `methods`), `credentials` entries
(`ref`, `destinations`, `headers`), explicit `tools` per role and `redirects`
(`none` or `same_origin`). Empty credentials and role tool lists are valid;
unknown/duplicate fields and grants outside the host tool matrix fail closed.
Snapshots are bounded to 64 KiB and contain references rather than secret values.
Proxy-Authorization is denied and task HTTP uses direct transport in v1.
Start sets `ApprovedConstraintsRef`; Planner plans cannot change it. Only the
trusted user approval command may change limits/current scope. No automatic
resume follows durable hard-budget exhaustion; continuation uses a new task.

The visible/editable small-task defaults, bounded by server maxima, are:

| Budget | Target default |
|--------|----------------|
| Time after Start acceptance | 30 minutes, including model/queue/user waits |
| Target request attempts | 1,000 across all task-owned traffic |
| Rate / target concurrency | 5 requests/s / 2 concurrent requests, also server-limited |
| Actual model calls | 40 total, including auxiliary/compaction/repair calls |
| Accounted input + output tokens | 200,000 total |
| Pre-Start model calls | At most 6, included in 40 |
| Accepted child launches | At most 12 |
| Child executor iterations | At most 12 per invocation; distinct from actual calls |
| Replans after initial plan | At most 3 |
| Inference concurrency | 1 in v1 |

Reservations precede effects and include outstanding work. Unknown delivery is
not refunded; only a proven unsent request can release its reservation. Role
changes, replans and restarts never reset counters. Inference limits apply to
every caller path; the single inference slot is released before tools or child
waits. Frozen backend context/output bounds remain separate from task budgets.
Estimated usage is marked as such;
token accounting without trustworthy provider usage is conservative, not proof
of exact physical model token consumption.

Rate/concurrency saturation waits within the deadline; hard-budget exhaustion
blocks new ordinary work and produces controlled cleanup/partial reporting.
Reducing a budget below existing use blocks additional spend without rewriting
history. Control reads, cancellation, reconciliation and factual finalization
have reserved capacity independent of inference availability.

## Completion, recovery and report contract

Step states are `pending`, `running`, `completed`, `needs_input`, `partial`,
`failed`, `cancelled`, `interrupted` and `skipped`. Skipping an unlaunched step
does not erase an unmet task requirement. Task terminal state additionally
requires resource reconciliation. No child result can overwrite a task Stop.

The report snapshot fixes exact sources, goal, scope/constraint history, budgets,
coverage and gaps. Reporter returns priorities as a subset; code appends every
other finding in stable order to a complete paged manifest. Recommendations
use typed in-snapshot source references and only `verify_reproduction`,
`inspect_diagnostics`, `review_error_handling`, `collect_inputs`, `manual_review`.
Comments are bounded advisory text. Model output cannot edit formal severity,
status, authorship or source evidence.

A mandatory bounded factual summary supports zero findings and model failure.
Oversized optional exports return a separate explicit error. Persisting a report
is idempotent; retrying storage does not regenerate inference. Immutable source
snapshot and final inference accounting have separate cutoffs. Required missing
analysis remains visible in a partial result. Task completion requires all
mandatory goal postconditions, a committed report and no active/unknown owned
resource. Further inference after accounting is sealed requires new work/version.

On startup, task-owned queues stay fenced until reconciliation; uncertain work
is interrupted rather than replayed. Recovery of that interrupted work requires
an explicitly started new task using retained results. Same-task continuation of
an answered `needs_input` child follows ADR-007 and never replays an old claim.
Sanitized event history is bounded, revisioned and cursor-based; stale
observations cannot roll back committed state.


### Native terminal-read progress

Within one native Planner interaction, successful `get_step_result` reads are
compared only when trusted context confirms settled owned work and the returned
observation names the requested step, a terminal status and cleanup_pending=false.
Canonical arguments, the complete canonical returned observation/result and
meaningful host facts establish identity. A second unchanged read adds fixed
`NO_READ_PROGRESS` guidance to the next fresh host boundary; a third ends that
interaction with the corresponding safe failure. Real tool evidence and accepted
child history remain intact. The guard does not manufacture finish or task success.

Pending/unknown work, cleanup, different step references, changed observations,
new guidance and normal pagination remain permitted. Usage/revision bookkeeping,
spare IDs, replan-capacity hints and acknowledgement of already delivered guidance
are not new evidence. The map is bounded by the native interaction's decision cap
and is not durable replay authority. A failed-turn observer does not restart it.
Existing proposal-rejection limits, permissions, Stop and overall budgets remain.

## Acceptance checklist

- [x] Role inputs and outputs use strict schemas. The host verifies references and postconditions.
- [x] A claimed step delegates at most once across retries and plan versions.
- [x] Explicit child finish, host validation and commit precede a completed Delegation.
- [x] Task-bound HTTP and model calls honor scope, budgets and Stop.
- [x] Crashes/unknown receipts preserve identities and block blind replay.
- [x] Exact run/attempt history grounds evidence and complete reports.
- [x] Production role adapters preserve application ownership and safe error boundaries.

Checked items describe implemented contracts exercised with controlled SDK,
SQL and built-product fixtures, including the complete HTTP path. Assess
decision quality separately for each model and scenario.

### Native Fuzzer background-operation field

The model-facing structured Fuzzer finish schema uses
`data.background_operation_refs`, distinct from HTTP input selectors named
`operation_refs` in the mutation catalog/draft. The runner renames this field
into canonical v1 `data.operation_refs` before final host validation and storage.
Values, outcome and evidence are unchanged; omitted, duplicated or mixed native
fields are rejected. Legacy/public v1 results keep their existing shape.

Owned `get_campaign_run`/`wait_campaign_run` observations expose
`result_references` with the exact background-operation, campaign, run and
statistics IDs. This projects durable identities only; it does not infer a
finding, a successful outcome or complete coverage. Host ownership and readiness
validation remain mandatory after the native finish.

### Empty Triage selection

When the frozen Triage selection has no finding IDs, its host catalog exposes
only `list_findings`; the native runner still supplies structured `finish`.
Finding and reproduction tools have no legal arguments for this selection and
are omitted. The list retains its exact run IDs, pagination and truncation flags.
An empty, complete list permits a ready result with empty assessment arrays;
an empty truncated selection cannot claim ready. Final host validation enforces
this distinction independently of the model and tool catalog.

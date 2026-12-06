# Autopilot

## Status and responsibility

### Current composed application

CLI composes TaskService, Planner/RoleFactory, Recon, managed HTTP Fuzzer, active
Triage, Reporter and Workspace. Task REST/SSE routes and React screens exist;
public admission follows the startup `AutopilotEnabled` setting. Construction,
recovery and observation do not start roles, inference or target execution.
Managed local inference currently supports macOS arm64 with the
reviewed llama.cpp/Qwen assets; external mode supports configured local or cloud
OpenAI-compatible servers. The separate HTTP detector options do not change
Autopilot’s approved execution scope.
See [layers](../architecture/layers.md), [managed runtime](../infrastructure/local-model-runtime.md)
and the [acceptance scope](#acceptance-scope).

The [role contract](../contracts/autopilot-roles.md) defines the wire and execution rules.

### Current planning intent

Task creation also supports explicit immutable `planning_mode=saved_analysis`.
Only new Recon steps are admitted; Workspace retains its private source-bound
Reporter preparation. Default/legacy tasks retain unrestricted planning. Native
role/ID schemas, public admission and report provenance reflect this intent;
permissions, budgets, Stop, history and explicit Continue keep their own checks.
Reporter omits finding-specific readers for an empty accepted source while
preserving truthful completeness flags and gaps. See
[ADR-010](../decisions/010-task-planning-intent.md).

## Implemented durable foundation

| Owner / files | Responsibility |
|---|---|
| `internal/autopilot/contract/` | Task, plan, role, attempt, report and Workspace contracts |
| `internal/autopilot/service.go`, `plans.go`, `delegations.go`, `controls.go` | Typed rules, immutable history, user commands and finalization |
| `internal/autopilot/budgets.go`, `traffic.go`, `permissions.go` | Durable admission, current authority and exact resource guards |
| `internal/autopilot/planner/`, `planner_service.go`, `planner_tools.go` | Native Planner interactions, scoped tools, decision/ACK boundaries |
| `internal/autopilot/roles/`, `role_factory.go`, `role_settlement.go` | Embedded profiles, one owned collector, validation and cleanup |
| `internal/autopilot/recon/`, `fuzzer_host.go`, `fuzzer_tools.go`, `triage_host.go`, `reporter_host.go` | Role capabilities, Fuzzer tool schemas and factual result checks |
| `internal/autopilot/attempt_host.go`, `attempt_execution.go`, `attempt_reconciliation.go` | Claim/preparation/execution ownership, cancellation, settlement and recovery |
| `internal/autopilot/workspace_runner.go`, `workspace_execution.go` | Bounded orchestration, diagnostics and explicit recovery |
| `internal/autopilot/workspace_report.go`, `report_source.go`, `report_publish.go` | Report preparation, immutable source, factual fallback, exact seal and accounting cut |
| `internal/autopilotadapter/` | Trusted input selection, ownership checks and evidence projections |
| `internal/operations/artifact_preparation.go`, `prepared_reproduction.go`, `internal/engine/reproduce_prepared.go` | Single-read private execution input and existing guarded evaluator |
| `internal/db/autopilot*.go`, migrations 044–046 and 049 | Atomic task/receipt/event storage, Stop lane, snapshots, budgets, attempts and frozen history |
| `internal/cli/runtime_autopilot.go`, `autopilot_*.go` | Concrete adapters, recovery and runtime composition |
| `internal/api/autopilot*.go`, `web/src/pages/Autopilot*.tsx` | Safe REST/SSE and user Workspace |

`web/src/components/AutopilotWorkspace.tsx` retains its public named exports.
Plan display lives in `AutopilotPlanView.tsx`, conversation and answers in
`AutopilotChat.tsx`, and saved attempts/reports in `AutopilotResults.tsx`.
These components retain their existing snapshot inputs, query keys and command
ownership; budgets and journal remain in the workspace module.

Lifecycle, admission and evidence regressions live beside these owners; composed
SDK/SQL/Engine checks live in `internal/cli/autopilot_*_test.go`. Live selected-model
evidence is separate from controlled fixtures; see [acceptance](#acceptance-scope).

TaskService provides typed creation, plan/start metadata, delegation/result,
action/resource, message/question, snapshot, Stop and finalization operations.
RoleFactory adds an executable child boundary. Recon's read-only application
adapter, managed HTTP Fuzzer and active Triage with whole-role acceptance are
implemented. Stage 9 adds the read-only Reporter and sealed report publication.
`BindTraffic` accepts an owned durable run link and constructs the
trusted HTTP guard. CLI `autopilotAgent` selects the saved backend and binds
every caller purpose to `AdmitModel`. Role adapters must use these
bindings; merely passing a task ID to a manual operation is insufficient.

Constraints snapshots have strict schema v1 (64 KiB maximum), exact HTTP(S)
origins, segment paths/exclusions, uppercase methods, credential references and
destinations, explicit per-role tool lists, and `none`/`same_origin` redirects.
All top-level fields are required; omitted roles grant no tools. The policy
contains no secret values. Execution adapters must declare their complete custom
credential-header inventory and pass trusted selected references. Proxy auth
is denied in v1 and guarded HTTP ignores ambient proxies. Restricted paths reject
ambiguous escaped traversal/separators; an unrestricted `/` without exclusions
may retain odd fuzz paths. Manual traffic keeps its existing behavior.

Start approves the exact displayed constraints. Planner plan acceptance changes
only the proposal reference; `ApprovedConstraintsRef` changes through the trusted
user command `ApproveConstraints`, never an agent tool. Existing work uses its
immutable delegation policy intersected with current approval. Narrowing affects
new sends; expansion cannot retarget an existing run. Live rate/concurrency
updates are revision-fenced, including duplicate old approvals.

Each HTTP binding retains at most its last parsed constraints policy, keyed by
snapshot ID and SHA-256. Every check still reads current task authority and
verifies snapshot identity, digest, kind, availability and expiry from storage.
Read or verification failure denies admission; cached parsing never substitutes
for a failed read. This cache belongs to one binding; there is no service-wide
cache or TTL for permissions.

Budget admissions are separate SQL permits, not task command receipts/events.
Authoritative usage overlays document reads; stale metadata saves cannot reset
counters. Permits reserve model input estimate plus full output allowance,
count all actual caller purposes, and cap pre-Start inference at six calls.
The process inference slot is one and is released before tools execute. HTTP
checks final URL/headers/cookies, redirects and every transport attempt, including
hidden keepalive retry. Global/task/campaign pacing and slots commit jointly.
Task time includes queue/user/model waits after Start; observer cancellation
does not cancel accepted work, while Stop/task cancellation reaches detached
preparation, engine execution and response-body reads.

Each permit prepays its settlement capacity; completion remains possible after
Stop or full storage quota. Unknown delivery retains its charge. Proven local
pre-dispatch model failure may refund; entering HTTP transport is conservatively
charged even if a write cannot be proved. Reported model usage above reservation
is retained. Hard target/model/token/time exhaustion durably closes subsequent
work and cancels runtime task roots; phase-only pre-Start limits still allow
explicit Start. There is no automatic budget resume in v1. Cleanup/factual
bookkeeping does not require inference. Outstanding permits fence terminal
finalization and compaction; restart marks them unknown without refund/replay.
If HTTP settlement fails, its charge remains reserved and requires later
reconciliation, rather than permitting another send. Active Triage reproduction
uses the exact-claim AttemptHost and the same permission, Stop and accounting
checks; an attempt ID alone never authorizes execution.

Each task is a bounded 2 MiB JSONB aggregate with stable entity identities,
immutable accepted plans/results and a command-receipt ledger. It is changed
only through typed service rules and transactional revision CAS. The SQL store
prepays its complete logical byte capacity at admission; ordinary updates leave
256 KiB of canonical JSONB capacity for terminal bookkeeping. Pending work also
reserves future receipt slots. The journal retains the newest 128 events; an
expired cursor explicitly requests a reset. Document and watermark are read
together. Event contents contain server-owned kinds/identities, not raw model
reasoning or tool output.

The small, separate budget ledger has its own monotonic revision. Each committed
reserve, settlement or first exhaustion write advances it without rewriting the
task document, task revision or event watermark. Idempotent retries retain the
version. Legacy/absent ledger versions read as zero. Store `View.BudgetRevision`
and public Workspace `budget_revision` accompany usage from the same SQL read;
reservation refunds and actual token settlement may legitimately reduce counters.

The separate preallocated control row is a monotonic Stop latch. It uses the
reserved SQL control pool and acquires no retained-data quota/task-row lock.
Stop cancels runtime-owned contexts after the latch commits; optional journal
repair cannot undo acceptance. Reads expose `StopRequested` separately from the
document revision, so delayed journal repair does not imply continued admission.
No campaign or reproduction is claimed stopped by this metadata layer.

Snapshots retain original bytes and SHA-256, at most 4 MiB each and 64 per task:
56 ordinary slots, four report-source slots and four final-report slots.
Explicit bounded compaction clears expired contents only for terminal tasks
with no unresolved work, preserving identity/digest tombstones. Task metadata,
receipts and their prepaid capacity remain retained; compaction is not complete
task-history deletion. CLI invokes one batch after successful startup recovery
and once per minute under the runtime context, even with public admission
disabled. Each call uses TaskService ownership/admission/drain, at most 100 rows
and a ten-second timeout. Failures produce a fixed-category warning and retry on
a later tick; canceled startup still aborts. Shutdown cancels and joins the
maintenance worker within the runtime budget. New admissions fail at the
configured storage/control limits. Explicit offline `storage -freeze-autopilot-task`
maintenance can release unused reserve for one fully settled, published terminal
history on schema 049 or newer. It retains identity, revision, receipts and seal,
rejects unresolved work, and makes the document immutable; it is not automatic
retention or task deletion. Report publication retains exact final report JSON
up to 128 KiB in the prepaid document's control headroom; reserved snapshot counts
prevent ordinary snapshots consuming report slots. The independent global disk/
logical-storage limit can still reject a snapshot write. An accepted seal retains
the same output bytes for later publication without another inference. Valid
source metadata and the exact sealed output may be written after Stop.

Startup adopts a new service epoch, interrupts uncertain work and preserves
unknown action/resource identities. SQL runtime-generation triggers fence old
process writes. No effects are replayed. Shutdown cancels task contexts and
preserves the [Autopilot final-write window](#application-boundaries).
Required historical steps remain mandatory; unresolved required failures permit
a partial result. Planner integration adds explicit versioned user replacement
of the goal/obligations; ordinary replanning cannot silently delete a failed step.

## Implemented role execution boundary

The [RoleFactory contract](../contracts/autopilot-roles.md#implemented-rolefactory-boundary)
owns exact input/profile/model identity, one durable dispatch claim and collector,
fresh native SDK execution, mandatory finish and factual validation before commit.
Construction validates the four embedded profiles without inference or discovery.
The configured context cap is shared by caller and SDK; mismatch fails before dispatch.

Roles consume 1–64 authorized sources; Reporter receives exactly one owned report
snapshot. Tools are constrained by exact names, profile groups, frozen/current
permissions and resource ownership. No ambient filesystem/shell, SDK builtin,
redelegation or permissive production fallback is granted. Structured native finish
and legacy string finish remain distinct bounded wire contracts, not text coercion.

Observation cancellation does not cancel accepted work. Stop, deadlines and runtime
shutdown do. Failed/partial/needs-input children retain effect ownership through
deterministic cleanup and metadata reconciliation; unknown work fences completion.
Only fixed `MODEL_*` categories reach public state. Raw reasoning/SDK diagnostics
stay private. A finished role never proves the whole task complete.

## Implemented Planner and Recon

Each explicit Planner interaction owns a fresh Conductor/ContextWindow, durable
turn and dispatch claim, at most 12 model decisions, and exact host tools. Restart
or a lost collector interrupts uncertain work without replay. Explicit native
finish ends the interaction; the verified pre-Start [PlanPrepared exception](../decisions/006-host-verified-plan-preparation.md)
completes only planning, without Start, child execution or synthetic finish.

The [role contract](../contracts/autopilot-roles.md#status-and-overview) defines
phase-specific tools, fixed snapshot/policy bindings, decision/ACK freshness,
bounded message delivery, advisory execution candidates/failures and no-progress
termination. Post-Start proposals cannot erase required history or repeat effects.
New step IDs come from the host's bounded UUIDv5 pool; model labels or fresh IDs
grant no work, permissions or extra capacity. [Identity rules](../contracts/autopilot-roles.md#entities-and-identity)
cover the DAG, future-result references and cumulative 32-step limit.

Planning, execution and reporting prompts are selected from trusted state, not
model prose. Reporting binds one accepted Reporter/source/plan version; stale facts
invalidate it. Exact authority packets, message batches and original goals are
never silently cut to fit context. Transport-only history projection and GPT-OSS
reasoning continuity follow the [LLM boundary](../infrastructure/llm-providers.md#agent-caller-and-application-integration),
without durable model memory or relaxed tool validation.

The read-only Recon metadata port reads at most 64 explicit recording UUIDs
and 512 exchanges within one SQL snapshot. That projection never reads HTTP
query values, headers, bodies, request IDs or schema examples. An input inventory retains
stable database exchange UUIDs, recording kind/order/completeness and at most
64 opaque operation UUIDs. Operation grouping uses exact origin/method and the
private normalized route; model-facing paths contain only `/[segment]` tokens.
Import checks private paths against its constraints before dropping literals.
The immutable inventory remains readable after source edits or deletion.
Recon result validation indexes selected sequence bounds once per operation and
complete scenario. A dependency requires an earlier selected parent and a later
selected child in the same scenario; independent, incomplete or unselected
exchanges supply no order evidence. Cycle checks remain separate. Recorded order
does not establish an authentication or data dependency.

Stage 7's production import separately captures complete original sessions and
the inventory metadata in one repeatable-read SQL snapshot. SQL checks total
private bytes and exchange count before loading payloads; publication additionally
checks the exact serialized 4 MiB limit. Each private session retains real
database exchange UUIDs, strictly increasing original sequence numbers and
SHA-256 of each canonical exchange payload. The inventory binds its opaque
`execution_ref` and `execution_sha256`; the private bundle binds task, inventory
and constraints identities. These facts must agree before publication.

Private `execution_input` snapshots precede inventory publication, expire after
at most 24 hours and retain the existing immutable owner/digest/tombstone rules.
An interrupted second publication can leave an unavailable-to-agents orphan,
never a partially executable selected input. Model tools cannot select or read
this private snapshot. The frozen Fuzzer draft later chooses setup and mutation
targets; the original capture does not rewrite their roles or session order.
Unsupported/unclassified/incomplete/oversized recordings and truncated request
bodies may still produce a metadata-only inventory through the explicit
`ErrExecutionInputsUnavailable` path. Such inventories have no execution ref;
they authorize read-only Recon and require a fresh trusted capture before
execution. Corrupt private header/schema/body encoding and storage errors do not
silently become that fallback. Neither expiry nor source edits/deletion permit
execution to reread mutable recording IDs.

Fuzzer retains the capture's constraints identity as source provenance. When a
later approved plan narrows scope, it rechecks the private final request bytes
against both that plan's policy and current approval. A valid retained source
does not require recapture solely because the policy reference changed; a
forbidden target or required setup request is rejected before dispatch.

`inspect_inputs` and `get_endpoint_tree` accept offset and page limit (1–16),
defaulting to 0/16. One immutable snapshot is bound by the host without a
`snapshot_id` field; multiple snapshots require one exact enumerated UUID.
Outputs are at most 32 KiB. Every read rechecks
snapshot ownership, kind, availability, expiry and digest. The CLI adapter
requires the manifest constraints identity to match both its frozen plan and
current approval. Changing scope requires a fresh trusted import before Start;
after Start a stale inventory cannot justify usable coverage under a new scope.
Private paths are never reconstructed from redacted snapshots or reread from
mutable recordings. Root Planner inspection applies the same current-scope
fence.

Recon result validation checks every reference, usable operation/exchange
membership and selected scenario order. Empty `ready`, foreign or invented
references, duplicate dependency nodes, cycles, self-dependencies and reversed
or independent-recording setup order are rejected. Truncated scenarios and
unclassified recordings require explicit missing inputs and an incomplete
outcome. Recorded sequence order does not prove an authentication or data
contract. Active crawl is excluded. Recon's result supplies observed input facts,
not authority for Fuzzer or Triage execution.

## Triage evidence and attempt history

Triage reads a frozen, redacted bundle of exact selected Fuzzer findings,
occurrence-run membership and historical artifact provenance. Capture reuses
verified bytes; source edits/deletion cannot change it and retention is at most
24 hours. Missing proof, truncation or a still-growing run prevents a complete
ready result. Model assessments never rewrite formal status or severity.

Active attempts use a separate prepaid journal, exact delegation/action/resource/
source identities, immutable terminal results and an owned claim/preparation/
execution/drain lifecycle. They never enter the manual queue. Lost ACKs retrieve
the first identity; cancellation/incomplete execution is not a negative verdict.
Unresolved attempts fence finalization and compaction. See [evidence tools](../contracts/autopilot-roles.md#implemented-read-only-triage-tools-81),
[attempt history](../contracts/autopilot-roles.md#implemented-attempt-bookkeeping-82)
and [active tools](../contracts/autopilot-roles.md#active-triage-role-tools-835).

## Implemented managed HTTP Fuzzer

Fuzzer receives nine exact host tools. The model selects inventory operation
UUIDs, test/time/worker/rate limits and one or more of `path_query`, `headers`,
`json_body`, `params`. The catalog supplies existing operator names and bounded
redacted operation details. Arbitrary configuration, target URLs, recording IDs,
backend changes, LLM mutation generation and sequence mutation are unavailable.
CLI validates a single-origin selection through the shared application rules
and current/frozen task policies. The first accepted draft fixes at most 64 KiB
of canonical private config, source refs/digests and explicit setup/target refs;
subsequent attempts to change that step's draft conflict.

Exact retained source bytes preserve original scenario order. Scenario setup
remains outside the mutation target mask; only selected target exchanges reach
the targeted planner. The engine consumes this source through a trusted context
capability without rereading mutable recordings. Controlled historical runs use
a distinct algorithm identity; ordinary Repeat explicitly rejects that identity
until repetition can preserve its target mask and source contract.

Each step has stable create/start action keys. Creation waits in Go for its
operation; a queued receipt is not a completed campaign. Application preparation
reserves the exact run identity, commits operation/run ownership and installs the
task HTTP guard before preparation or target sends. Detached work retains task
cancellation and shared budgets. `get_campaign_run`/`wait_campaign_run` consider
the exact preparation operation and run together; failed preparation without a
run row terminates waiting. Findings use run associations rather than the latest
campaign totals. Output `operation_refs` identify background operations, while
draft operation refs identify selected inventory operations; statistics refs
address the exact run.

Default `run_terminal` readiness requires an observed `FINISHED` run and settled
owned work. `STOPPED`/`FAILED` cannot justify `ready`. Explicit `run_started`
readiness requires an observed start and a service-counted Go observer backed
by durable pending state. The child may finish while the exact run remains
owned; active work still prevents task finalization. The observer uses the task
deadline rather than the individual tool's bounded wait and performs no model
calls. Stop/shutdown cancels preparation/execution and permits bounded control
settlement. Lost acknowledgements recover only existing owned operation/run
links; unconfirmed cancellation, read failure or adapter panic retains unknown
identities and fences further work. Restart interrupts uncertain work and never
replays create/start effects.

## Implemented Reporter and task reports (9)

The trusted caller first invokes `CaptureTaskReportSource` while no Planner turn,
child, unresolved resource, attempt or budget permit is active. Source storage
kind is `report`; JSON kind is `task_report_source`. It captures input identities/
digests, goal and revisions, ordered approved `ConstraintHistory`, known policy
snapshots, exact owned runs, all persisted finding–run associations, safe evidence,
attempt results/availability and retained step results. Legacy documents expose
only known history; missing snapshots, runs and evidence create explicit gaps.
`ReportRunFindingRefs` preserves associations whose finding row was deleted.
Unique findings, association count and raw run counters are different fields.

The caller then prepares a Reporter step referencing that existing source and
runs native Planner/RoleFactory. Four read-only tools expose a bounded summary,
step results, finding detail and evidence from the same snapshot. Finding detail
includes exact captured run statistics and attempt pages of one by default,
configurable through `attempt_offset` and `attempt_limit` (1–4). No execution
claim, private source byte, request key or engine port crosses this boundary.
Priority IDs and typed recommendations must reference captured findings; priorities
reorder the complete manifest without filtering other findings.

The embedded Reporter directive scopes `ready` to completion of the assigned
report, including a complete exact zero-findings report. Capture-time `running`
state, absence of active runs and out-of-scope checks do not require waiting or
invented questions. Missing essential observations still require a concrete
`partial` limitation or `needs_input` question. Coverage gaps remain factual;
the host never promotes a declared outcome or delegates task finalization to it.

Reporter step-result reads keep the captured flat shape. If a result makes the
32 KiB tool response too large, presentation retains step metadata, sets
`result: null` and `data_omitted: true`, and includes the original summary when
it fits. The summary may also be omitted; an oversized minimal projection still
fails. This is an explicit incomplete view, never a rewrite of the immutable
source or retained role result. Planner's separate observation envelope has its
own explicit result-omission marker.

`PublishTaskReport` runs after child/Planner completion. It consumes retained
advice or creates a factual fallback without inference. A `needs_input` Reporter
keeps its questions; their later cut does not invalidate prior facts. User answers
and new guidance do invalidate the old source. `ReportSeal` retains exact final
`task_report` JSON, up to 128 KiB, in the prepaid document. Final model/HTTP usage
has a later accounting cut than source capture. SQL checks exact counters and no
outstanding permits/attempts under the same task/quota locks used for admission.
The immutable seal rejects new model/target admission and new attempt writes;
lost acknowledgements and snapshot-write retries reuse its exact retained bytes.
Stop permits factual source metadata and exact sealed output, including output
publication after a terminal write; it never permits late successful completion.

Source bounds are 10,000 manifest findings, 256 KiB evidence and 4 MiB total.
Oversized policy/analysis payloads are removed with explicit gaps; a manifest that
cannot fit is unavailable rather than falsely empty. `ManifestComplete` and
`CountsExact` expose completeness and lower-bound counts. The mandatory bounded
summary survives these limits; unavailable full manifests/oversized exports return
`ErrLimit`. Rendering escapes user/model text in HTML and JSON.

Separate `Finalize` requires a committed report for `completed`, actual valid
required work, at least one non-Reporter goal obligation, coverage after goal
revisions, complete/exact sources, no blocking gaps or unanswered questions and no
active/unknown owned work. Unfinished optional steps remain advisory. Workspace
connects these application operations to explicit user commands; construction and
observation dispatch nothing. Controlled SDK/SQL tests do not establish real-model
quality; see [acceptance](#acceptance-scope).

## Implemented workspace, public API and recovery (10)

`Workspace` projects explicit wire types from `contract/workspace.go` and
`contract/workspace_execution.go`; private
Document, execution bytes, claims, epochs, command keys/hashes and ReportSeal bytes
are never serialized. The CLI injects it into the API through a consumer-owned
capability. `/api/v1/autopilot/tasks` supports bounded list/create, task snapshot,
configure/plan/start/stop/resume/messages/answers, replay/stream and exact report/attempt
reads. Ordinary commands require a canonical UUID `Idempotency-Key`; explicit
Resume instead addresses an accepted Start and a runtime delivery generation.
Command bodies
reject unknown, duplicate, case-aliased and null fields. Existing API Host/Origin,
Bearer, no-store and connection rules apply, including fetch-based SSE.

Create admits metadata even if its fixed backend is currently unavailable;
execution resolves that backend without selecting a replacement. Configure binds
the explicit recording selection and host-expanded scope to stable immutable
identities. A lost acknowledgement observes the first policy, private execution
capture and inventory rather than rereading mutable traffic. The first policy
fixes a 24-hour input retention cutoff; a new configuration has a new identity.
Start confirms the exact displayed plan version and constraints ref. Stop needs
only the task ID and key, including before a Start response is received.

Planner.Submit returns only after the turn and exact claim have committed.
Model/role work and the bounded workspace runner belong to TaskService, independent
of HTTP observer cancellation. After explicit Start or new user guidance, the
runner continues only on meaningful domain progress, waits for owned work using
metadata reads, pauses for questions, and prepares source → Reporter
plan → native Planner/RoleFactory → publication → separate Finalize. Failed or
unavailable Reporter uses the factual fallback with ineligible completion for new
Workspace reports. A reporting-purpose Planner cannot finish before the assigned
delegation settles; the host rechecks that postcondition. A no-progress interaction ends
with a partial report, not repeated inference. Stop drains actual work before a
cancelled report. Uncertain ownership or incomplete cleanup remains unresolved.
Neither startup recovery nor GET/SSE/reconnect resumes dispatch.

If finalization pauses after a saved Stop, the workspace offers an explicit
Finish stopping action. It repeats Stop through the existing command boundary,
using the original key when available or one stable recovery key per task
after a reload. The saved Stop permits only cleanup and factual reporting.

When analysis has settled but report-source publication failed before a seal,
an explicit retry of the accepted Start can resume report preparation under the
original receipt. A completed Planner interaction does not block this repair.
This exact-key Start behavior remains compatible. The browser's separate Resume
action needs no retained Start key or body: a private typed checkpoint commits
the accepted Start and latest user wakeup in their existing command CAS.
Optional public `execution` metadata distinguishes a running orchestration worker
from a paused one using a public runtime instance and monotonic revision, without
changing task state or the journal watermark. Safe phase/failure fields contain
no private errors. A recoverable snapshot supplies only `recovery.start_ref`.
`POST /api/v1/autopilot/tasks/{id}/resume` binds that reference, `instance_id`,
`execution_revision` and `expected_revision`, returning the original Start receipt.
Repeated delivery of the current accepted generation does not wake another worker;
superseded generations conflict. A later failure requires another explicit user
action with fresh metadata. Stop, questions, unknown effects and current authority
remain fenced. Legacy documents without checkpoint proof do not invent it, and
GET/SSE/reconnect never dispatch work. Runtime diagnostics are bounded and are
not a second durable task journal.
Workspace execution records a private progress baseline with the accepted turn;
completion commits the selected reporting phase and its exact facts in the same
document write. This also covers a no-progress turn with unfinished analysis.
Metadata reconciliation can settle a failed completion without repeating model
or target work. An ordinary Planner consumer does not select Workspace reporting,
and a completed turn which made useful progress can continue analysis. Legacy or
direct reporting entry points retain the separate, reserved report-request write.
The runner still waits for owned work and preserves pending questions and
unapplied guidance. It does not repeat completed analysis; Reporter, if still
needed, uses its normal permissions and budgets. A pending newer command keeps
priority over an old Start retry. Sealed reports reuse their exact saved output.

A required typed analysis child returning `needs_input` can continue only after
bound answers and explicit user ContinueStep. The host creates fresh successor
identities without rewriting prior effects/history; unknown work still blocks it.
Only a committed ready successor can cover the original obligation. This is not
Pause/resume after Stop; exact cloning, acknowledgement and budget rules are in
[ADR-007](../decisions/007-user-approved-step-continuation.md).

Every observation projects snapshot, bounded replay and watermark from one task
read. Impossible/expired cursors receive reset plus the authoritative snapshot;
Stop latch changes are sent even at the same revision/sequence. SSE has shared
observer admission, bounded read/write deadlines and shutdown cancellation.
The UI rejects older revisions/watermarks, deduplicates observations and never
clears an observed Stop or revives a terminal task. It separates command receipt,
task state and connection freshness. Unknown command acceptance retains the same
frozen key/body for explicit retry; reconnect performs reads only.

The UI exposes task creation, inputs/scope/budgets, plan history, Start/Stop,
questions, journal, exact runs/attempts, paged report manifests and export. The
five-role panel distinguishes observed work, owned-resource activity and pending
cleanup. Focus follows
the active child; explicit local selection pins another role without dispatch,
polling or permission changes. Original role identity remains visible.

Retained event/admission order determines recency, never UUID order. Ambiguous
ordering is explicit; old success cannot mark a new pending successor ready.
Historical cleanup and owned runs/attempts stay visible across plan versions.
Summaries are inert JSX; private drafts/command bodies stay in bounded memory.

## Product acceptance and startup availability (11)

The Autopilot workspace is available by default. Disable it at startup with
`FFUUZZ_AUTOPILOT_ENABLED=false` or `-autopilot-enabled=false`. The configuration
editor displays the running value as read-only. CLI still constructs, recovers
and drains existing task ownership while public access is disabled. Unavailable
routes return `AUTOPILOT_UNAVAILABLE`; UI
checks effective availability before mounting task queries/mutations/streams.

Report capture checks live collectors/preparations as well as persisted status;
a terminal journal entry alone does not prove owner quiescence. Wakeup admission
failure preserves the accepted Start/Message/Answer/Stop receipt and exposes an
unknown/interrupted outcome for exact-key retry; Stop's independent latch wins.

Controlled tests cover native SDK, SQL, built-product/UI, command replay/restart,
budgets, Stop and unknown work. Real-model checks use a separate acceptance scope.

### Acceptance scope

Controlled product and browser tests check application behavior. Evaluating
model decisions requires a separate run with the exact source revision, model,
configuration and scenario. Evaluate a full HTTP workflow independently from
saved-metadata checks, package tests and startup checks.

## Architecture

```text
User → TaskService / runtime controls → Planner (sp4rk Conductor)
                                            │
                                      delegate_role
                                            │
                                       RoleFactory
                                            │
                          fresh Executor + ContextWindow + RunSubAgent
                                            │
                            Recon | Fuzzer | Triage | Reporter
                                            │
                            scoped FFUUZZ application capabilities
                                            │
                              existing engine / replay / storage
                                            │
                         validated, committed StepResult → Planner
```

FFUUZZ implements `RoleFactory` and its Planner-facing `delegate_role` tool.
sp4rk v0.18.0 supplies Conductor, Executor, ContextWindow, profile loading,
`RunSubAgent` and events. It is a library, not an additional role. One common
factory creates all four child roles; this design adds no second general agent
framework and no deterministic plan scheduler that replaces Planner's choices.

| Role ID | Responsibility | Boundary |
|---------|----------------|----------|
| `planner` | User interaction, planning, delegation and decisions after results | Cannot expand permissions or bypass host validation |
| `recon` | Inspect selected inputs, operations and scenario dependencies | Read-only in v1; no active crawl |
| `fuzzer` | Configure and observe existing FFUUZZ fuzzing | One frozen configuration, campaign and run per step |
| `triage` | Interpret evidence and request controlled reproduction | Formal status and detector results remain code-owned |
| `reporter` | Recommend priorities and next actions from a report snapshot | Code renders facts and preserves the complete result set |

Role IDs and original display identities are stable; static role art exists.
All roles may use the same selected backend with
different prompts, contexts and tools. v1 admits one active child delegation
per task and one inference call at a time; engine network workers have their
own shared task and server limits.

## Application boundaries

TaskService owns task rules and defines the storage, operation,
model and execution ports it consumes. The CLI composes concrete adapters.
REST, MCP and agent tools consume narrow application capabilities. Neither
task rules nor role tools import concrete SQL/engine implementations or a
transport adapter. Recursive architecture checks cover the application and
role packages. See [layers](../architecture/layers.md).

During [runtime shutdown](../architecture/layers.md#composition-and-lifetime),
SQL stays available to admitted Autopilot cleanup until the work returns or five
seconds have elapsed since TaskService shutdown began, even if the shared
deadline ends earlier. Task ownership and an epoch/revision fence protect
dispatch and commits after process ownership changes. A database journal is
authoritative; SDK caches, best-effort blackboard persistence and transient SDK
events do not replace committed task state. Raw agent reasoning is excluded
from the public journal and persisted UI history.

## Lifecycle

Before Start, Planner may inspect selected data, ask questions and propose a
validated immutable plan. The user starts the exact displayed plan and
constraints version. Pre-Start model work is bounded and cannot send traffic
to the target. The execution deadline begins when Start is accepted.

Task states are `planning`, `ready`, `running`, `waiting_user`, `stopping`,
`completed`, `partial`, `failed`, `cancelled` and `interrupted`.
An unanswered question blocks new actions. Already accepted work may continue
under its original instructions and the current restrictions until stopped or
its deadline expires. An ordinary chat message is queued for the next Planner
decision boundary; receipt is separate from application of the message.

Planner normally starts with Recon, then selects Fuzzer, Triage and Reporter
steps as required. The server checks plan dependencies and permissions before
every delegation. Replanning preserves completed results and the original
goal; deleting required work from the latest plan cannot justify `completed`.
Only an explicit user revision changes the goal or expands authority.

Stop fences new dispatch and network admission immediately after acceptance,
then cancels and observes all task-owned resources, including preparation and
reproduction. Previously admitted in-flight requests may still settle. Unknown
resource state keeps the task `stopping`; a late role result cannot overwrite
Stop. Observation, cleanup and factual persistence retain control capacity when
ordinary budgets are exhausted.

After a crash, startup reconciliation runs before task-owned queues can send.
Uncertain work is marked `interrupted`, observed and cleaned up; it is not
blindly repeated. Recovery of interrupted work after restart requires a new task
referencing saved results. Explicit same-task continuation of an answered
`needs_input` child follows ADR-007; it does not replay interrupted work.
There is no user Pause/resume feature in v1.

## Execution and reporting invariants

- Commit exact action/resource ownership before effects; retries observe durable
  identities and never repeat an unknown send.
- Frozen inputs preserve exchange versions/order and setup/target roles. Expired
  or missing bytes fail explicitly instead of rereading mutable recordings.
- Observe the exact owned run and preparation operation. A receipt is acceptance,
  not execution success; finding occurrence, unique finding and hit counts differ.
- Evidence, fresh reproduction and model hypotheses stay distinct. Incomplete or
  cancelled comparisons cannot establish a negative detector verdict.
- Report snapshots and seals retain provenance, completeness/gaps and exact output.
  Reporter priorities cannot omit findings from the complete paged manifest.
- `completed` requires persisted reporting, satisfied mandatory goal obligations,
  no unanswered questions and no active/unknown owned work. SDK finish is insufficient.
- Model failure permits a factual partial report; optional export failure cannot
  block cleanup. Later work never rewrites a sealed report or resets accounting.

Exact fields, limits and validation are specified by the [role contract](../contracts/autopilot-roles.md#completion-recovery-and-report-contract).
UI command/state/freshness and role presentation follow the [Workspace boundary](../contracts/autopilot-roles.md#public-workspace-boundary-10).

## v1 scope and exclusions

v1 uses HTTP and user-selected recordings/imports, one explicitly selected
backend (the managed local engine or a configured local or cloud OpenAI-compatible
server), existing mutation/detection/confirmation/minimization, and sequential children.
Manual FFUUZZ workflows remain independently available; offline ML pause
remains a separate capability decision.

Active crawl, LLM payload generation, gRPC autopilot, parallel child agents,
automatic model selection/fallback, automatic crash continuation and arbitrary
shell/SQL/filesystem/network tools are outside v1. This does not remove the
corresponding existing manual capabilities from FFUUZZ.

## Related

- [Role and task contracts](../contracts/autopilot-roles.md)
- [ADR-005](../decisions/005-sp4rk-autopilot.md)
- [LLM transport](../infrastructure/llm-providers.md)
- [Finding evidence](../contracts/finding-evidence.md)

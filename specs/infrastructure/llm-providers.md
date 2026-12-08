# LLM transport and workflows

## Responsibility

Provide optional model analysis, descriptions, grounded reports and finite
mutation plans through `github.com/v0lka/sp4rk/llm` v0.18.0. FFUUZZ owns prompts,
evidence preparation, budgets and output validation; sp4rk supplies the shared
LLM transport. Analysis is advisory and does not change a finding's formal
status or severity.

The application permits local and cloud OpenAI-compatible servers through the Chat
Completions protocol. Legacy profiles retain the existing loopback default;
explicit managed mode prepares and starts the reviewed llama.cpp/Qwen profile.
See [managed local runtime](local-model-runtime.md).
Other hosted-provider protocols available in the SDK are not enabled by this
integration. A separate `AgentCaller` supplies the bounded model boundary for
Autopilot. Its runtime composition is described in the
[current application overview](../domains/autopilot.md#current-composed-application).
Startup validation and construction perform no inference. Model profile setup is
separate from [workspace availability](../domains/autopilot.md#product-acceptance-and-startup-availability-11).
Offline ML triage remains paused independently of these LLM flows. HTTP detectors
can independently opt into the local Qwen embedding profile.
Protocol compatibility, controlled product checks and real-model decision quality
are separate acceptance gates. See the
[acceptance scope](../domains/autopilot.md#acceptance-scope).

Planner step identity generation also belongs to FFUUZZ. A deterministic
per-task UUIDv5 pool supplies bounded unused `new_step_ids` in host context;
the model copies issued values and preserves unchanged accepted IDs. Proposal
schemas bind step creation to exact existing/issued choices with a finite
pattern. Cross-references retain canonical UUIDs; host DAG/source validation
requires declared plan steps and dependency membership before plan commit.
Each complete role branch retains its own creation-ID pattern, concrete types
and all six required fields. Factoring these constraints beside `oneOf` is
unsupported by the tested llama.cpp native grammar converter even when ordinary
JSON Schema admission remains equivalent; the compatibility regression checks
self-contained branches after SDK normalization. The exact lowercase canonical
UUID pattern makes a separate `format:uuid` assertion redundant; removing only
that assertion preserves local admission and the pinned native grammar.
Dependencies and result references do not repeat the UUID pool. Initial context
retains phase/task identity/goal/version only. The mandatory fresh boundary retains selected/effective policy
references, limits, issued IDs and the post-Start execution/failure brief.
The task-context reader retains
only identity, observed plan version, usage and accepted-step pagination; it
does not duplicate authority or the goal in retained tool results.
No authority is delegated to the
lean initial message or the model, and the accepted plan language is unchanged.
The cumulative retained-step maximum stays 32, with no allocation tool, extra
inference, persisted pool or silent repair of labels. Canonical wire types,
native tool calling, command receipts and host PlanPrepared validation remain
unchanged. This contract change still requires the separate real-model
acceptance run; it does not establish model adherence by itself.

## Key Files

| File | Role |
|------|------|
| `internal/llm/factory.go` | Resolve configuration and construct the shared provider |
| `internal/llm/profiles.go` | Startup registry of immutable default and named profiles |
| `internal/llm/profiles_agent_test.go` | Agent selection and isolation from existing text workflows |
| `internal/llm/agent.go` | Native agent caller, explicit context/output bounds and usage observation |
| `internal/llm/agent_json.go` | Bounded JSON, inline tool schemas and argument admission |
| `internal/llm/agent_contract.go` | Raw agent envelope, canonical response and usage provenance |
| `internal/llm/sp4rk.go` | Fixed per-profile Router, explicit protocol and final-text handling |
| `internal/llm/sp4rk_contract.go` | Per-call format/token compatibility, raw-envelope checks and retry suppression |
| `internal/llm/provider.go` | Shared analysis, description and report entry points |
| `internal/llm/payloads.go` | Bounded payload-generation interface and strict payload parsing |
| `internal/llm/report.go` | Report-plan validation, render-budget preflight and deterministic rendering |
| `internal/llm/response.go` | Input preflight, strict analysis/root-cause parsing and text validation |
| `internal/llm/schema.go` | Analysis schema including required root cause |
| `internal/llm/http.go` | Configured local/cloud bounded transport and safe failure classification |
| `internal/config/llm_profiles.go` | Strict named-profile parsing and environment key references |
| `internal/model/llm_error.go` | Finite public error codes and safe messages |
| `internal/operations/llm_report.go` | Report admission, frozen input and durable job lifecycle |

The former `openai.go`, `anthropic.go` and `ollama.go` adapters are removed.

## Public API and ownership

`NewProvider(cfg config.LLMConfig, logger zerolog.Logger) (triage.LLMProvider, error)`
returns `nil, nil` when disabled. Enabled configuration passes through
`config.LLMConfig.Resolve()` before construction. The logger argument remains for
caller compatibility; SDK diagnostics are discarded.

The private provider implements the consumer-owned `triage.LLMProvider` methods
`AnalyzeFinding`, `GenerateDescription` and `GenerateReport`, plus
`mutate.PayloadGenerator.GeneratePayloads`. All four workflows use the same
private `chatClient` boundary. Its immutable request carries system/user prompts,
a token budget and an optional structured-output schema.

Before model readiness or dispatch, text workflows use the same simple token
counter as native estimate mode. The estimate includes both system and user
messages with framing and the response format actually sent; `json_schema`
therefore includes its schema, while `text` and `json_object` do not count an
unsent schema. Estimated input plus the full requested output must fit 90% of
the frozen profile's `context_tokens`. Overflow returns `LLM_INPUT_TOO_LARGE`
(HTTP 422; model failure category `MODEL_CONTEXT_LIMIT`) without loading or
calling the model. The byte-size limit remains independent. Cancellation and
expired deadlines retain precedence; no input is clipped and no output
allowance is reduced to make a request fit. Text workflows always use this
estimate, including on profiles whose native calls select `llama_cpp` exact
preflight. The estimate does not guarantee the actual tokenizer/template size.

Each profile owns a reusable client and fixed Router. A call explicitly supplies
the configured model and `ProtocolChatCompletions`. The Router has only that
profile's OpenAI-compatible provider/model mapping, with `registry=nil`: there
is no automatic model selection or provider fallback. Default estimated profiles
perform no metadata discovery; explicit native exact preflight observes only
the selected local loaded instance as described below.
External mode does not download models or manage the external server. Managed
mode downloads only reviewed catalog assets after an explicit Settings action,
then lazily starts its own llama.cpp; see [managed runtime](local-model-runtime.md).

Application services own acceptance, idempotency, persisted analysis history,
batch/report jobs, cancellation and recovery. The provider does not own those
lifecycles or write their database records.

## Configuration and profiles

| Setting | Application default and constraint |
|---------|------------------------------------|
| Enabled | `false`; disabled provider construction performs no inference |
| Provider | `openai`, denoting the protocol rather than the hosted OpenAI service |
| Base URL | `http://127.0.0.1:1234/v1`; HTTP(S), local or cloud, without URL credentials, query or fragment |
| Model | Application default `openai/gpt-oss-20b`; an enabled provider requires a nonempty explicit name without whitespace/control characters, at most 256 bytes |
| API key | Optional; supply it when local-server authentication is enabled |
| Timeout | 120 seconds; active range 1 ms..10 minutes; direct zero values resolve to the default |
| Max tokens | 4096; active range 1..32768; zero resolves to the default |
| Context tokens | 8192; configured loaded server context, active range 1..2,000,000 and strictly greater than max output tokens; never resizes/reloads the server |
| Response format | `text`; also accepts `json_object` and `json_schema` |
| Context preflight | `estimate` by default; `llama_cpp` explicitly enables final-wire native token counting against the reviewed server API; empty resets to estimate |

`NewRegistry` constructs text-workflow connections and freezes resolved agent
configuration during startup. `default` uses global
LLM settings; `FFUUZZ_LLM_BACKENDS` permits at most eight additional profiles in
at most 64 KiB of JSON. IDs match `^[a-z][a-z0-9_-]{0,31}$`; `default` is reserved.
Keys use `api_key_env` references, never inline `api_key` values. Unknown,
duplicate, differently cased and null fields are rejected. Named profiles
validate even when disabled; invalid declarations fail startup.

Global `FFUUZZ_LLM_CONTEXT_TOKENS` / `-llm-context-tokens` and named
`context_tokens` configure each loaded server context independently, defaulting
to 8192. Explicit context values must be positive, at most 2,000,000, and greater
than the resolved output allowance. Saved edits require restart. This setting
does not confirm loaded server capability, resize a model or initiate metadata
queries; the operator must keep it consistent with the actual local load.

Loaded-instance concurrency is a separate operator setting from a request's
`parallel_tool_calls=false`. Under local MLX memory pressure, testing the same
load with parallelism 1 is an operating recommendation, not an FFUUZZ config
mutation or guaranteed protocol fix. For external profiles, FFUUZZ never changes
server parallelism, unloads/reloads a model or raises its loaded context automatically.

`CampaignConfig.llm_backend` selects a profile; empty means `default`. Accepted
work retains its resolved provider and configured identity. Unknown/disabled
profiles fail instead of silently selecting another model. Public profile
metadata exposes ID, provider, model and enabled state, not endpoint or key.
Saved connection changes take effect after restart.

`Registry.Agent(id, AgentOptions)` constructs an independent agent caller from
the selected frozen profile. Empty ID selects `default`; nil registries and
unknown or disabled profiles return `ErrBackendUnavailable`. Construction does
not perform inference. `Registry.Get` still returns the same text-workflow
`triage.LLMProvider`; agent completion policies do not change that provider.
The registry owns one low-level agent HTTP connection pool per enabled frozen
profile. New agent callers reuse that pool, while each retains its own client,
Router, preflight, execution options, admission callbacks and private continuation.
Structured-finish children still share their parent's Router and keep separate
private continuation. Clearing one interaction never closes another's active
exchange. Idle connections retain the existing 90-second timeout; the standalone
`NewAgentCaller` constructor retains an independent pool. Managed wrappers and
bounded response buffering stay outside the shared low-level transport.

`ModelIdentity()` and `ModelUsed` contain `openai/<configured model>`. They are
configured provenance tags, not immutable weight digests or proof of the actual
model identifier returned in the raw HTTP response.

## Workflow and output contracts

### Finding analysis

Input preparation uses the bounded redacted finding-evidence contract. Typed
input and final prompts are bounded to 128 KiB; evidence preflight visits at most
4096 nodes and depth 16. Captured content remains untrusted evidence.

Analysis accepts one complete UTF-8 JSON object, at most 64 KiB, with exactly
seven required fields: `classification`, `severity`, `confidence`,
`exploitability`, `remediation`, `description` and `root_cause`. Missing, duplicate,
unknown or null fields, surrounding prose and trailing data fail. Confidence is
finite and within [0, 1]; severity normalizes to a supported enum.

The nested root cause has exactly `category`, `confidence`, `summary` and
`evidence`. References contain exact `source` and `marker` fields.
`triage.PrepareRootCause` validates grounding against the supplied evidence and
adds server-owned advisory/version/limitation fields. A syntactically valid
hypothesis with unsupported evidence fails. The parser records `AnalyzedAt` in
UTC; the provider adds its configured `ModelUsed`.

### Description

Descriptions use `EvidenceSystemPrompt`, at most `min(maxTokens, 256)` tokens,
and nonblank UTF-8 text bounded to 32 KiB. They request no structured-output
schema. Timeout/cancellation still applies.

### Grounded report

`GenerateReport` requests a strict plan with exactly `finding_order` and
`next_steps`. The order must be a permutation of all supplied finding IDs.
At most one next step may reference each finding; actions are limited to
`verify_reproduction`, `inspect_diagnostics`, `review_error_handling` and
`manual_review`. Invented/duplicate IDs, omitted findings, extra claims and
free-form report prose fail.

FFUUZZ renders the report from the validated plan and escaped supplied metadata.
Severity, classification and description are labeled as supplied/unverified
data. Model output cannot invent authorship, diagnostics or exploitability.

Public report-job admission permits at most 100 findings and 60 KiB of prepared
input JSON. The lower-level provider input guard allows at most 1000 summaries
within its 128 KiB input/prompt budget; this is not the public selection limit.

The production provider's `ValidateReportInput` preflights the longest permitted
rendering, including Markdown escaping and recommendations, against the 32 KiB
output limit. Operations invokes this validator before accepting a new report
job; `GenerateReport` repeats it before inference. Oversized input/rendering
fails with `LLM_INPUT_TOO_LARGE` or `LLM_REPORT_TOO_LARGE`, rather than silently
clipping evidence. Empty direct input returns a deterministic report without
calling the model.

### Finite mutation plan

`GeneratePayloads` receives opaque target IDs, finite semantic categories and
length buckets, not original field names, values, HTTP requests or credentials.
It returns only a strict `payloads` object with exact `target_id`/`value` rows.
Validation bounds target/count membership, rejects duplicate rows and applies
the local network-destination policy. Values are at most 512 UTF-8 bytes; the
decoded payload response is at most 32 KiB.

The engine prepares the finite plan before workers start. Workers apply it
locally without per-mutation model calls. Exact finding replay uses the saved
request; model/prompt/plan provenance accompanies applied changes.
Preparation preserves safe typed provider failures, including context overflow;
untyped provider errors retain the generic preparation failure without raw data.

## Response formats and SDK compatibility

`sp4rk_contract.go` preserves FFUUZZ's per-call output format and `max_tokens`
dialect because sp4rk v0.18.0 does not expose all required nested SDK options.
Analysis, report plans and payload plans supply their own schemas; descriptions
do not. `json_schema` includes the workflow's strict schema, `json_object`
requests JSON mode, and `text` relies on prompt instructions plus the same local
strict parser. A text-mode response is still required to satisfy its JSON contract.

Before SDK normalization, the raw Chat Completions envelope must contain exactly
one assistant choice, `finish_reason=stop`, no refusal, no function call and no
tool calls. FFUUZZ validates the SDK's completed response and uses the captured
original final text instead of whitespace-normalized output. Reasoning fields
are not copied into the result.

For structured workflows in `text` mode, only the two observed exact Harmony
prefixes `<|channel|>final <|constrain|>json<|message|>` and
`<|channel|>final <|constrain|>JSON<|message|>` may be removed before parsing.
Other prose, reasoning channels, Markdown fences and trailing control tokens
are not repaired.

## Agent caller and application integration

`NewAgentCaller(cfg config.LLMConfig, opts AgentOptions) (*AgentCaller, error)`
implements the pinned SDK's `agent.LLMCaller` (`Call(context.Context,
llm.ChatRequest) (*llm.ChatResponse, error)`). Disabled configurations return
`ErrBackendUnavailable`; enabled configurations resolve with the existing local
profile rules. Construction performs no model discovery or inference.

`Registry.Agent` resolves its frozen per-backend context when options omit it.
Explicit `AgentOptions.ContextTokens` can lower that configured cap but cannot
raise it. The direct `NewAgentCaller` constructor still requires positive
options greater than the profile's maximum output allowance. `ContextLimit()`
reports the effective immutable limit. CLI carries it through `RoleModel` to
both native Planner and child tracked ContextWindows; a caller/window mismatch
fails before provider dispatch. This caller does not infer loaded context from
a model name or use the SDK's context fallback.

`AgentOptions.Admit` receives the validated effective input/output reservation
and fixed model identity before inference I/O, for executor and auxiliary purposes.
Exact mode performs bounded metadata/count reads before this reservation.
It returns an admitted context plus synchronous settlement callback. Its wait
counts against task time, while provider timeout starts afterwards. Settlement
failure is returned without repeating inference. Local validation failures do
not reserve budget; cancellation already known before transport is proven unsent.
CLI's task caller binding selects the saved immutable backend and reserves via
`TaskService.AdmitModel`; a process-wide inference slot is held until settlement
and released before tool execution. Standalone text workflows remain independent.

The caller fixes the selected model and Chat Completions protocol, caps output
at the profile's `MaxTokens`, forces `stream=false` and disables parallel tool
calls. For the existing strict native executor/default completion policy, the
per-call transport also sends `tool_choice:"required"`. Permissive callers and
explicit routing/compaction/summarization calls omit that field. The SDK has no
tool-choice option, so the existing bounded compatibility transport sets it
without changing model responses or enabling retries/fallback. Required tools
still pass the same native envelope, argument and application checks.
Requests are text-only in v1. Message history and aggregate tool
definitions are each bounded to 128 KiB, with additional count, depth and node
limits. In default estimate mode, a local token estimate includes message framing,
historical tool calls, sanitized tool schemas and the output reservation, with
10% of the explicitly configured context kept as headroom. This estimate is not
proof of the actual model tokenizer's input length.

An oversized local context estimate returns the safe `ErrContextLimit` identity
before inference admission or transport in estimate mode, with no consumed model-call reservation.
Its closed application category is `MODEL_CONTEXT_LIMIT`; cancellation, Stop
and shared-budget failures retain their higher precedence. No raw provider
response, endpoint or prompt content is included in this category.

Planner and child role persistence use the same closed categories from
`autopilot/contract/model_failure.go`, with fixed application-owned display text:

| Code | Meaning |
|------|---------|
| `MODEL_CONTEXT_LIMIT` | Configured context preflight failed |
| `MODEL_TOOL_CALL_MISSING` | No complete native tool call was returned |
| `MODEL_PROTOCOL_INVALID` | Tool-call response envelope was invalid |
| `MODEL_ARGUMENTS_INVALID` | Arguments failed the required schema |
| `MODEL_OUTPUT_INCOMPLETE` | Output ended before completion |
| `MODEL_REFUSED` | An explicit refusal was returned |
| `MODEL_REQUEST_REJECTED` | Local server rejected the request |
| `MODEL_UNAVAILABLE` | Server or selected model was unavailable |
| `MODEL_AUTH_FAILED` | Server rejected authentication |
| `MODEL_RATE_LIMITED` | Server limited requests |

Unknown codes are not passed through; these categories never copy raw SDK or
provider errors, response bodies, reasoning, prompts, endpoints or credentials.
A category is not proof of the server's underlying runtime cause; detailed
server diagnostics remain separate. Stop, cancellation and shared-budget errors
retain their own precedence and identities. These native-agent categories are
separate from the established text-workflow `LLM_*` categories below.

Post-Start Planner proposals also have an application-owned `NO_PLAN_PROGRESS`
tool result for an unchanged otherwise-admissible next plan. Its acceptance CAS
stores no additional plan or replan usage. A trusted goal revision not covered
by the current accepted version permits a new covering version even when work
definitions stay unchanged. This guard changes no native tool/finish grammar.
Oversized Reporter step-result presentation similarly returns flat metadata
with `result: null`, `data_omitted: true` and a summary when it fits; immutable
report sources and retained role results remain unchanged.

Tools are supplied by the host for this call. Every response must contain one
complete assistant choice, either a nonblank text turn with `finish_reason=stop`
or exactly one known function call with `finish_reason=tool_calls`. Refusal,
legacy function calls, multiple choices/calls, truncation and malformed fields
fail before Executor can run a tool. Printed tool syntax is never executed.

Tool arguments must be one UTF-8 JSON object within 32 KiB, with bounded depth
and node count. Duplicate keys, trailing data, unsupported numeric ranges and
fields outside the finite original tool schema fail. The host's original
schema is validated locally; SDK schema normalization does not confer
permission. Tool schemas are inline finite object schemas in v1: references,
remote/file loading and arbitrary additional object properties are excluded.
Action-specific task ownership and permission checks belong to the implemented
application tools; recognizing a tool call never grants execution authority.

Planner's caller compacts only exact older user-role packets recorded from its
trusted Boundary callback. The newest authority stays complete; older packets
retain their entire delivered `user_messages` or are omitted when empty. The
original input occurrence, unregistered user JSON and system/model/tool messages
are unchanged. SDK trajectory and durable ACK history are untouched; this
projection happens before AgentCaller counts the actual outgoing request.
The original input remains protected even if equal to a registered packet.

Three rejected plan proposals categorized `NO_PLAN_PROGRESS` or
`IDENTITY_CONFLICT` stop the current Planner interaction with `ErrNoProgress`,
without synthetic finish or goal success. Reads and idempotent delegation
observations cannot reset the count. Only trusted boundary changes to goal/plan
version or execution context reset it; task budgets are not replenished.

Page defaults also belong to application adapters, not SDK repair. Planner
`get_task_context` defaults omitted arguments to offset 0/limit 8. Recon readers
default to 0/16; a sole immutable snapshot is host-bound without `snapshot_id`,
while multiple snapshots require an exact enumerated ID. Explicit invalid/null
fields remain errors. No model call, target request or permission is created by
omitting page arguments.

`RequireExplicitFinish=true` rejects a text-only turn for executor/default
calls and by default requires the host to supply `finish`. The default finish contract has
exactly one nonblank string field, `answer`. `WithStructuredFinish()` creates an
immutable child clone that instead accepts the nonempty object defined by the
host's advertised finite finish schema. It retains model/context/output,
admission, settlement and usage observers; concurrent original callers retain
their string contract. A genuine native envelope and schema validation remain
mandatory. The generic transport preserves the actual call ID/name/argument
bytes and does not parse printed protocol syntax or create a synthetic call.

The Planner-only host option `AllowDeferredFinish` permits a temporarily hidden
finish with a nonempty strict primary catalog while a verified reporting target
is unsettled. It does not accept text or unadvertised native calls; required tool
choice and accounting remain unchanged. Structured child clones reset the option
and always require finish. The host rechecks its reporting postcondition before
success and advertises finish again only after actual delegation settlement.

Production Recon/Fuzzer/Triage/Reporter use that capability with a complete
role-result schema in the actual SDK descriptor, so both native window reserve
and AgentCaller preflight count the actual wire schema. After schema and typed
role validation, `autopilot/roles` alone projects the exact structured JSON into
the SDK's internal `{answer: string}` finish input, retaining the real call
identity. Both raw and encoded-wrapper byte limits remain 32 KiB. The final
trajectory input/ID and SDK output must match that captured projection; host
reference/postcondition validation and result commit are still required.
No role policy or UTF-8 bounds are removed when the duplicate fenced schema
example is omitted from the structured system profile. The transport imports
no autopilot role types and performs no role completion or factual validation.
Legacy direct callers without the capability retain their string-wire schema;
Planner's string finish is unchanged. Permissive direct Planner callers and
explicitly marked auxiliary calls may return text. Production Planner uses the
strict native completion policy, including required tool choice. An Executor
finish is not a Task completion decision. The Planner adapter still rejects
plaintext completion. Its narrow pre-Start exception uses a host-verified
PlanPrepared result after an exact durable proposal, with native PauseChecker
and final CAS validation; it does not synthesize a model response or relax this
transport policy. The sp4rk v0.18 executor polls the pause checker while a
tool call is in flight and cancels each tool's derived context when the call
completes; FFUUZZ's checker therefore admits the native pause only at step
boundaries (never while a host tool executes) and the prepared proof tracks
the owning interaction context, never the short-lived tool-call context.
See [ADR-006](../decisions/006-host-verified-plan-preparation.md).

Agent responses use the same bounded transport and retry suppression as text
workflows, through a separate per-call policy. Raw envelopes are checked before
SDK normalization. Only admitted content, tool arguments and usage enter the
canonical SDK response; provider reasoning fields are excluded from returned
messages and trajectories. Original admitted content/argument strings are
preserved rather than repaired.

GPT-OSS tool loops need a separate transport-only continuity exception: the
provider's raw `reasoning` or `reasoning_content` is retained in a private,
in-memory caller session and returned in the next matching wire history. LM
Studio accepts both fields; replay preserves the actual provider field. This
data never enters SDK messages/Steps, durable task state, role results, events,
logs or the UI, and is never used as a tool call, completion or authority.
The exception follows the official [GPT-OSS history requirement](https://developers.openai.com/cookbook/articles/gpt-oss/handle-raw-cot);
it does not authorize parsing printed protocol text or repairing model output.

Each native interaction owns its own session; a structured child clone starts
with an empty session. Replay requires the exact first system/user messages and
the ordered assistant/tool chain to match, while allowing fresh trusted user
boundaries. Missing or mismatched cached continuation fails closed before
inference admission. Each raw field is bounded to 32 KiB, combined semantic
history including replay to 128 KiB, and the encoded wire request to 1 MiB.
Private bytes count in context and input-token reservation before admission;
neither context nor shared budgets increase. Finish, error, cancellation,
settlement failure and explicit interaction cleanup clear the entire session.
This repairs a proven history omission; whether it explains a particular
server parser/channel failure still requires a separate real-model result.

`UsageObserver func(AgentCallUsage)` runs synchronously once per `Call`, including
local rejection. It receives token counts and `Attempted`, `Estimated`, `Failed`
flags, without content or connection secrets. A shared observer must be safe
for concurrent calls. `Attempted` means transport dispatch began, not proof the
server performed inference. Valid provider counts are retained even when the
answer is rejected. With partial usage, valid reported components are retained;
missing/invalid components keep estimated input or the reserved output allowance.
A request rejected locally has no inference charge. TaskService retains budget
state and implements aggregate admission and the inference semaphore.

The caller itself constructs no TaskService or role execution. TaskService is
wired into application lifetime; RoleFactory consumes this caller through a
CLI-selected, budget-bound port. Its four embedded profiles cannot override
the saved backend, redelegate or gain ambient tools. SDK execution is covered
with controlled fixtures. The CLI composes Planner and all four production role
adapters without startup dispatch. Workspace owns the bounded orchestration
triggered by explicit commands; REST/SSE and the task UI observe safe application
projections. Task-owned attempts and report sealing retain their independent
ownership, cancellation and accounting fences. Model/tool protocol compatibility
and decision quality require separate opt-in checks. See the
[target autopilot contract](../contracts/autopilot-roles.md) and
[implementation status](../domains/autopilot.md#current-composed-application).

## Transport and failure invariants

Managed embeddings preserve safe HTTP failure categories and finite readiness
categories supplied through `ModelFailureCode()`. They distinguish missing model
preparation, unsupported platforms, private-cache violations, asset integrity and
engine startup/exit failures. Unknown codes map to `EMBEDDING_PROVIDER_UNAVAILABLE`;
raw errors are never forwarded. Cancellation and deadlines take precedence.

- External profiles connect to their configured local or cloud HTTP(S) endpoint.
  TLS certificate verification remains enabled; inherited proxy/dial hooks and
  redirects cannot route model evidence elsewhere. Managed profiles retain their
  private Unix-socket transport.
- Profile credentials and endpoint remain authoritative over hosted SDK
  environment defaults. `OpenAI-Organization` and `OpenAI-Project` headers are
  removed; SDK logs cannot print model text, tool arguments or credentials.
- HTTP response headers are bounded to 32 KiB and bodies to 1 MiB, independently
  of the tighter decoded-output budgets.
- Router retries are disabled. The contract transport also suppresses nested SDK
  retries and preserves the safe underlying failure category.
- Per-call contexts preserve earlier parent deadlines and cancellation. Analysis
  and reports use the configured token budget; payloads cap it at 4096.
- Concurrent calls share clients but keep policy, final text and result state
  isolated per call. Upstream error bodies and URLs are not returned.

| Failure | Stable public category |
|---------|------------------------|
| HTTP 401/403 | `LLM_AUTH_FAILED` |
| HTTP 404 | `LLM_MODEL_UNAVAILABLE` |
| HTTP 429 | `LLM_RATE_LIMITED` |
| HTTP 5xx or connection failure | `LLM_UNAVAILABLE` |
| Local text input/context overflow | `LLM_INPUT_TOO_LARGE` |
| Other provider request failure | `LLM_REQUEST_FAILED` |

Cancellation/deadline errors preserve their context identity. These safe failure
categories do not expose upstream response bodies or credentials.

## Verification and quality boundaries

Local fixtures in `provider_test.go`, `sp4rk_test.go`, `structured_test.go`,
`local_transport_test.go`, `root_cause_test.go`, `report_test.go` and
`payloads_test.go` cover protocol/format isolation, budgets, strict parsing,
grounding, report preflight, stable errors, single-attempt failures, configured endpoints
routing, environment isolation and concurrent reuse without a real model.
`text_context_test.go` checks workflow rejection before readiness/dispatch,
the 90% boundary, sent-schema accounting, profile isolation and cancellation.

`agent_test.go`, `agent_schema_test.go` and `profiles_agent_test.go` additionally
exercise a real SDK Executor/ContextWindow with local model fixtures, strict
finish, rejected tools, numeric/schema bounds, concurrent reuse, cancellation,
usage after rejection and isolation from existing text workflows.

`live_agent_test.go` provides the separate opt-in native tool compatibility
check. Set `FFUUZZ_LIVE_AGENT_TEST=1`, an explicit `FFUUZZ_LIVE_LLM_BASE_URL`,
`FFUUZZ_LIVE_LLM_MODEL` and `FFUUZZ_LIVE_LLM_CONTEXT_TOKENS`, with optional
`FFUUZZ_LIVE_LLM_API_KEY`, then run
`go test ./internal/llm -run '^TestLiveLocalAgentToolCompatibility$' -count=1 -v`.
Only synthetic input and a read-only stub tool are used; no fuzzing or target
traffic occurs. This test is skipped by default. Passing it verifies a small
tool protocol sequence, not multi-role decision quality.

`live_local_test.go` is separate opt-in synthetic acceptance through
`FFUUZZ_LIVE_LLM_TEST=1` with an explicit local endpoint/model and output
directory. It checks expected diagnostic categories as well as format and
advisory status. Such a benchmark does not establish vulnerability-detection
accuracy or calibration on real human-labeled findings. Transport correctness,
diagnostic benchmark results and real-world quality must be reported separately.

## Related

- [Configuration](config.md)
- [Triage](../domains/triage.md)
- [Finding evidence](../contracts/finding-evidence.md)
- [Startup wiring](../contracts/cli-infrastructure.md)


## Exact native context preflight and bounded terminal reads

[ADR-009](../decisions/009-native-context-preflight.md) defines the explicit
`context_preflight` capability. Global env `FFUUZZ_LLM_CONTEXT_PREFLIGHT` and
`-llm-context-preflight`, named backend JSON, saved settings and runtime metadata
use the same strict values `estimate`/`llama_cpp`; omitted/empty resolves to estimate.
Existing default connections and non-agent text workflows retain their behavior.
Changing this field neither loads a model nor resizes its server context.

The exact native path measures the final serialized SDK request, including
private continuation, tools, required choice and template kwargs, through the
same server's `/chat/completions/input_tokens`. Its input count and full output
allowance must fit the unchanged90% effective cap before token reservation.
`/props` and `/v1/models` verify the reviewed b11669 build, configured model/alias,
loaded per-slot context and text-only capability around counting and after queue
admission. No exact counts are cached; supported observed-instance consistency
is not an atomic model-reload guarantee. Count/metadata failures stop exact mode
without falling back to the generic estimate. Proven-unsent calls do not spend
inference allowance; a post-admission rejection still settles its accepted lease.

Counting is independently bounded. Shared-slot waiting remains under the task
lifetime; model-generation timeout starts after admission. Cancellation/Stop,
private-session serialization, configured authentication, same-origin endpoint routing,
response/request byte bounds and SDK retry suppression remain enforced.

Planner additionally guards repeated `get_step_result` observations of terminal
work: identical canonical arguments/result under unchanged meaningful host facts
get one fixed `NO_READ_PROGRESS` advisory on the second read; the third ends the
interaction with that safe failure. Original tool evidence stays unchanged in
native history. The advisory belongs to the existing fresh JSON authority packet;
if it cannot fit, the interaction fails without trimming user guidance.
Accounting revisions, spare IDs and remaining-budget hints do not create progress.
New guidance, plan/goal/policy/input changes and changed committed observations
reset comparison; pending work, cleanup, different steps and ordinary read pages
retain their normal behavior. Task completion still requires its own saved facts,
not success of this guard or a fabricated native finish.

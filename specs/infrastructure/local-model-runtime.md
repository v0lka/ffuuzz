# Managed local model runtime

## Responsibility

`internal/localmodel` owns explicit preparation of reviewed model/runtime assets,
lazy startup, readiness and shutdown of the local chat and embedding processes. It
imports no other internal packages. The CLI composes it; `llm.Registry` consumes
the `ManagedConnection` port and REST retains the narrow `LocalModelService`.
Planner, roles, permissions and inference accounting retain their existing owners.

`manager.go` retains shared state, readiness and process lifecycle;
`preparation.go` holds setup, registration and runtime-asset preparation methods
on the same manager. `assets.go` owns bounded downloads and extraction. Each
download closes its private client's idle connections when it returns.

## Configuration and user flow

There is no first-run wizard, startup download, automatic filesystem scan or
cloud fallback. The chat preparation panel is shown when the FFUUZZ engine is
selected in Settings. The separate embeddings panel can be opened independently
of chat mode. Viewing either panel reads status only. Configuration edits retain
the existing restart semantics; preparation requires a separate click.

`FFUUZZ_LLM_MODE` / saved `llm.mode` selects `external` (legacy/default) or
`managed`. External profiles retain their configured local or cloud endpoint and never
start or stop an FFUUZZ engine. Managed profiles use catalog ID
`qwen3.5-9b-q5_k_m`, fixed context16384/output2048/np1/90s, thinking off and exact
`llama_cpp` preflight. The user-facing model name, runtime and sampling settings
cannot select another binary/model in managed mode. Named backend declarations
accept the same mode/model fields. No active task has a global model switch.

Managed distribution currently supports the reviewed macOS arm64 release.
Other platforms expose an unsupported status and retain external connections.
Adding another platform requires reviewed release artifacts and acceptance.

## Asset admission

The compiled catalog pins the Qwen GGUF revision, exact size and SHA-256, and
the official llama.cpp b11669 Darwin arm64 archive with exact size/SHA-256.
Only these fixed URLs may be downloaded; user/model text cannot supply a URL,
executable, launch flags or trust decision. Interrupted downloads retain private
partial files and can resume on another explicit preparation request. Publication
requires the full expected size and digest. Download writes admit only a regular,
single-link partial file; Unix opens reject symlinks and check the descriptor
against the inspected path. Hashing uses that descriptor, and a private staging
rename checks its identity before publication without copying the model. A
cancelled download retains its partial bytes for the next explicit request.
Runtime extraction rejects escaping
paths, parent-directory symlinks, escaping links, devices, excessive entries and
expanded size. A process lock fences concurrent installation by other instances.

An existing path refers to a file on the server computer, not the browser's file
upload. It is canonicalized, read and checked against the catalog. It stays in
place and is neither copied, moved nor deleted. A successful private registration
is published only after the engine is also prepared. Failed imports preserve the
previous valid registration. Unknown weights are never passed to the model parser.
Registered weights and installed runtime files are checked again before loading.
All integrity inputs must be regular files: metadata is bounded before parsing
(`model.json`:8KiB, `runtime-files.json`:128KiB), runtime hashing is bounded to
512MiB/4096 entries and checks cancellation between read chunks and entries.
Unix read opens are nonblocking and the opened descriptor is checked against
the inspected file, so a FIFO cannot retain startup/readiness admission. Runtime
library symlinks remain valid only when they resolve within the canonical runtime
directory to regular files; ordinary parent aliases such as macOS `/var` work.

Assets live under the OS user cache `ffuuzz/local-model`; the startup-only
`FFUUZZ_LOCAL_MODEL_DIR` can choose a private server-side cache. Registration,
downloads, keys and process work directories are private. The runtime archive is
checked before extraction and an installed-file manifest detects later changes.
Hashes establish identity against our reviewed catalog, not universal safety.
This feature does not claim OS sandboxing or support arbitrary untrusted models.

## Lifecycle

Construction creates no model process and performs no inference or discovery.
An enabled managed connection gets a virtual HTTP origin and random authentication
key. HTTP is dialled only through the owned engine’s Unix socket in a private,
short-lived directory under `/tmp`; no loopback TCP port is reserved or probed.
The pinned runtime supports socket paths through `--host`. Before the first model call, readiness checks registered
assets and starts the engine; missing assets return a preparation error, without
downloading anything. Readiness precedes native inference timeout/preflight;
existing task admission and budgets still govern generation. Startup reserves
no target/model permits. Engine loading itself does not dispatch a role or HTTP
check. The existing Plan/Start distinction remains authoritative.

Setup, load and unload are serialized; status reads hold only a short mutex.
One chat process is shared across roles and tasks. An optional Qwen3-Embedding-0.6B process uses the same verified runtime installation, its own registration and private socket. Preparing either profile is explicit. Embedding capability reads report preparation state without loading the model. The engine uses a clean
environment without database/control/provider credentials, offline mode, a private Unix socket,
and disabled built-in web UI, agent/MCP facilities and context shifting.
Readiness checks the authenticated expected build and model alias.

Preparation status reads distinguish unsupported platforms from missing
model preparation without reading or hashing assets, downloading files
or starting inference. An unloaded model remains prepared. Successful
status reads do not replace asset verification before engine startup.

Readiness errors preserve existing sentinel matching and carry a finite
`ModelFailureCode()` category through consumer-owned ports. Categories distinguish
missing preparation, unsupported platforms, private-cache violations, asset
integrity failures and worker startup/exit failures; they never contain paths,
keys or process output. The returned error owns the category, independently of
later status changes. Cancellation and deadline errors returned by readiness
retain their identity through consumer error mapping.

If launch-directory or key-file creation fails after asset verification,
readiness publishes `error` with `ENGINE_START_FAILED` before returning the
existing unavailable sentinel. Completed filesystem failures leave no active
readiness work or intermediate verification status. Existing cancellation and
process-cleanup paths keep their phase-specific behavior.

An internal FFUUZZ worker owns the native process. Its stdin pipe is a liveness
lease held by the main application: EOF after application death kills and reaps
the exact child and removes the private work and socket directories. Normal unload/shutdown
uses the same path. No PID/port discovery or broad process termination is used.
The private worker command is not an API, model tool or user-facing setup command.
Preparation retains ownership of its temporary directory through every early
return, including executable/pipe construction failure. Ownership transfers to
the registered process waiter only after successful start and worker handoff;
both the waiter and crash worker retain their existing cleanup responsibilities.
Cancelling a load kills that owned load. Cancelling one inference does not unload
another task's shared engine. Explicit unload rejects an active bounded HTTP
exchange; subsequent AI work can load the prepared model again. The managed
wrapper encloses the provider's bounded response-buffering transport, so its
active-request lease includes reading the complete network body. A composition
test holds a partial response open and verifies busy unload, completion and
cancellation through the actual Registry/SDK/provider/manager chain.

`app.Runtime` closes local-model admission together with its other components,
cancels preparation and owns draining. Partial startup cleanup also closes it.

## REST and UI

- `GET /api/v1/local-model`: catalog and safe in-memory state; no effects.
- `POST /api/v1/local-model/prepare`: one source (`download=true` or an existing
  path) and the reviewed model ID; returns202 while owned preparation continues.
- `POST /api/v1/local-model/cancel`: cancels preparation/loading.
- `POST /api/v1/local-model/unload`: unloads an idle engine;409 while busy.

The routes accept optional `purpose=embeddings`; omitted purpose selects chat. Routes inherit control API authentication/origin policy. Preparation is bounded,
single-flight and cancellable; observer disconnect does not cancel accepted setup.
Responses never include API keys, model paths, private arguments or model text.
The UI polls only while preparation/loading is active and offers explicit refresh,
cancel and unload. External chat mode exposes connection settings without its own
engine preparation panel; the separate embeddings section remains available.

## Validation

Tests cover no-effect reads/construction, exact checksum rejection, retained
registrations, resume/corrupt downloads, archive confinement, concurrent lazy
startup, unload during requests, changed assets and owner-crash cleanup. Native
product acceptance is separately opt-in in `TestLiveManagedEngineHTTPWorkflow`.
It verifies both synthetic HTTP paths through the built application's own engine,
real SQL, four ready roles, factual complete reports, managed finding controls and
restart without engine launch/repeated work. Unlike the external-server wire probe,
it does not claim independent observation of every provider token/response byte.

See [LLM transport](llm-providers.md), [configuration](config.md) and
[acceptance scope](../domains/autopilot.md#acceptance-scope).

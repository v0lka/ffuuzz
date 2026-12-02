# Configuration loading and saved settings

`internal/config` owns typed settings, defaults, validation and startup precedence. `internal/settings.Service` owns the server-selected `.env` editor independently of REST. Configuration changes are saved for the next process start; they are not applied live.

## Startup precedence

`Load(args)` starts with `DefaultConfig()`, loads `.env` without replacing present environment variables, reads effective environment values and finally applies explicit CLI flags. `ParseDotEnv` supports startup variable expansion while preserving escaped and single-quoted dollars. Missing `.env` is allowed; unreadable or malformed input fails configuration loading. On POSIX systems, a readable file with nonempty credentials or connection settings and group/other permission bits produces one warning. Loading neither changes file permissions nor prints secrets; saved editor writes retain their private-file publication rules.

Editable scalar fields share `ParseSettings`, `SettingFields` and `Config.SettingValues`. Some invalid environment values use parser defaults and warnings; unsupported model protocol, unsafe addresses and other strict startup checks fail. Explicit invalid flags fail before application construction. `SettingValues` includes private strings and is not a public API response.

`Config.SettingOrigins` records each catalogued field's selected source before dotenv mutates the environment and after explicit flags are parsed. Present empty environment values prevent dotenv from setting that variable; the effective parser default is marked as a fallback. Origins retain no original secret values. Advanced resource, storage, access and connection settings keep their own strict validation.

Defaults and accepted ranges are defined in code, not duplicated in this document. The required Go version is declared in [`go.mod`](../../go.mod).

`runtime.max_workers` and `runtime.rps` are the process-wide traffic caps, loaded
from `FFUUZZ_MAX_WORKERS` and `FFUUZZ_GLOBAL_RPS`. The saved editor exposes them
under `runtime`, with the same validation and startup provenance. Campaign limits
remain additional per-campaign settings. Legacy `workers`/`rps` and
`FFUUZZ_WORKERS`/`FFUUZZ_RPS` retain their previous read/write compatibility, but
do not control execution; the UI does not present them as performance controls.

## Editor service

The CLI constructs `settings.New(path, startupConfig)` and injects it into the API. The service provides:

- `Read(ctx)`: saved literal strings plus defaults; it does not expand references against process secrets. Database connection strings and model API keys are masked. Sending the mask retains the saved secret; an explicit empty value clears it.
- `Save(ctx, update)`: partial updates with independent omission/empty/false semantics, validation of supplied fields and the resulting file, serialized read/modify/write, private temporary-file publication and atomic replacement. Edits operate on complete logical assignments, including quoted multiline values and `=`/`:` delimiters. A setting-looking line inside an unrelated quoted value remains data. Unrelated parsed values are checked before publication. Existing comments, literal strings and a user-selected symlink are preserved. Cancellation is checked before work, after acquiring the editor lock and before replacement.
- `Runtime(ctx)`: an immutable copy of effective startup values and their provenance, separately from the file editor. Database credentials, model keys, control tokens and known secret values expanded into normally public fields are masked.

Saved listener validation uses `config.ParseSavedSettings` and the same TLS
policy as startup. A non-loopback API requires both TLS paths, and a partial
pair is invalid even on loopback. Environment values inherited before dotenv
loading (including explicit empty values) and explicit TLS flags retain their
precedence. Values loaded from the old file are not mistaken for inherited
overrides when the file is edited. Private listener values remain absent from
the editable response. Saving performs no certificate/key reads; startup still
loads and verifies the configured pair. File existence at a later restart is
not guaranteed by a successful save. Rejected updates leave the file unchanged.
The native host's `runtime` API-listener policy remains authoritative during
validation: its loopback address, token, origins and cleared TLS pair are copied
from the startup snapshot instead of re-enabling external-server profile values.
This does not exempt a managed non-loopback listener from the shared TLS policy.

The settings UI warns before leaving a changed form or unloading its document;
section/hash navigation retains the shared draft. It never stores replacement
secrets in browser storage. A blank model-key input retains the saved key. A
separate reversible removal action stages an explicit `llm.api_key=""` patch for
Save, without touching the running process or environment/CLI overrides.

`GET /api/v1/config` and `PUT /api/v1/config` retain the editor's existing wire forms. `GET /api/v1/config/runtime` provides effective values, source (`default`, `file`, `environment`, `flag` or `runtime`), fallback/redaction flags and the policy that saved changes require restart. It does not claim that every saved edit will win against environment or flag overrides after restart.

## Autopilot availability

`Config.AutopilotEnabled` defaults to `true`. Disable the Autopilot workspace with `FFUUZZ_AUTOPILOT_ENABLED=false` or `-autopilot-enabled=false` at startup. Environment and flag precedence follow the same rules as other catalogued settings. `GET /api/v1/config/runtime` exposes the effective boolean string and provenance as `fields.autopilot_enabled`. This setting is read-only in the configuration editor and requires a process restart.

With the feature disabled, every valid autopilot route returns `503 AUTOPILOT_UNAVAILABLE`; no public task command can reach model or target dispatch. Startup still constructs task services and reconciles old task ownership/resources before listeners start, and shutdown still drains them. All manual campaigns, recording, replay and analysis capabilities keep their existing admission. Enabling the feature does not select inputs, expand permissions, start tasks or resume old work.

## Model connections

The current built-in transport uses the OpenAI-compatible protocol for local or cloud servers, with configurable endpoint, model, timeout, output/context limits and structured-response dialect. LM Studio is the default local connection. Server-owned named profiles may select another configured connection; credentials are resolved on the server and omitted from ordinary config serialization. Unsupported provider names and unsafe endpoints fail validation. The provider registry owns selection and availability; application handlers do not create providers from request-supplied URLs.

`LLMConfig.ContextTokens` defaults to 8192. Set `FFUUZZ_LLM_CONTEXT_TOKENS`,
`-llm-context-tokens`, or a named profile's `context_tokens` to match the model's
loaded server context. The active range is 1..2,000,000, strictly greater than
the resolved maximum output tokens. An invalid explicit startup value fails;
it cannot silently fall back to a larger assumed context. Omitted named-profile
values resolve to 8192; explicit zero, null and invalid values fail validation.

The saved editor exposes `llm.context_tokens`; edits require restart and do not
change the effective runtime value or resize/reload an external model server. This is an
operator-configured limit, not automatic confirmation of a model-card maximum
or loaded server capability. Configuration and construction make no discovery
request or inference call. Each backend's frozen limit supplies both the native
Planner/child ContextWindow and the agent caller's local request preflight;
generic host defaults cannot raise that configured limit.

## Related

- [`../architecture/layers.md`](../architecture/layers.md)
- [`../contracts/api-engine.md`](../contracts/api-engine.md)
- [`../contracts/control-api.openapi.json`](../contracts/control-api.openapi.json)


### Native model context preflight

`FFUUZZ_LLM_CONTEXT_PREFLIGHT` / `-llm-context-preflight` select `estimate`
(default) or `llama_cpp` for native autopilot connections. Omitted/empty string
resolves to estimate; literal `0`, case/whitespace variants and other nonempty
values are invalid. Named `FFUUZZ_LLM_BACKENDS` entries use `context_preflight`;
when omitted they independently default to estimate. The global value configures
the default profile, not every named backend. Saved settings and runtime metadata
expose the same field; saved edits require restart and leave active calls intact.

Exact mode requires the reviewed selected llama.cpp API and loaded context to
match configuration. It counts before inference admission, performs no startup
network I/O, and stops when unsupported instead of silently using an estimate.
Non-agent text workflows retain existing behavior. See
[ADR-009](../decisions/009-native-context-preflight.md) for supported identity,
timeout, accounting and reload limitations.


### Local engine selection

`FFUUZZ_LLM_MODE` / `llm.mode` selects legacy `external` or explicit `managed`.
`FFUUZZ_LLM_MANAGED_MODEL` / `llm.managed_model` accepts only the reviewed Qwen
catalog ID. These fields are also available in named backend declarations.
Managed mode resolves context/output/timeout/preflight to the reviewed profile
and records effective global values as runtime settings. Changing saved mode
requires restart; a separate explicit preparation action registers existing
verified weights or downloads them. The startup-only `FFUUZZ_LOCAL_MODEL_DIR`
overrides the private OS user-cache location; it is not a model-supplied path.
[Managed runtime](local-model-runtime.md) defines lifecycle and platform support.

# INDEX

Start here to find the spec relevant to your task. Scan the **Task → Spec** table, then follow the links.

## Task → Spec

| Task | Spec(s) to read |
|------|-----------------|
| Understand the overall architecture | [`architecture/layers.md`](architecture/layers.md) |
| Trace a request through the system | [`architecture/data-flow.md`](architecture/data-flow.md) |
| Add a new anomaly detector | [`domains/anomaly-detection.md`](domains/anomaly-detection.md) |
| Add a new mutation strategy | [`domains/fuzzing-engine/mutate.md`](domains/fuzzing-engine/mutate.md) |
| Add a new API endpoint | [`contracts/api-db.md`](contracts/api-db.md), [`contracts/api-engine.md`](contracts/api-engine.md) |
| Change campaign lifecycle, grouping | [`domains/campaign-management.md`](domains/campaign-management.md), [`domains/fuzzing-engine/engine.md`](domains/fuzzing-engine/engine.md) |
| Modify MITM proxy behaviour | [`domains/traffic-capture/mitm.md`](domains/traffic-capture/mitm.md), [`architecture/security-model.md`](architecture/security-model.md) |
| Modify recording/storage | [`domains/traffic-capture/recorder.md`](domains/traffic-capture/recorder.md), [`contracts/proxy-recorder.md`](contracts/proxy-recorder.md) |
| Change manual test-browser capture or provenance | [`domains/manual-browser-capture.md`](domains/manual-browser-capture.md), [`infrastructure/desktop-runtime.md`](infrastructure/desktop-runtime.md) |
| Modify endpoint normalization | [`domains/traffic-capture/endpoint.md`](domains/traffic-capture/endpoint.md) |
| Modify finding triage, severity, categorization, grouping | [`domains/triage.md`](domains/triage.md) |
| Prepare redacted finding evidence for later ML/LLM work | [`contracts/finding-evidence.md`](contracts/finding-evidence.md) |
| Manage the bundled local engine, reviewed model files or preparation UI | [`infrastructure/local-model-runtime.md`](infrastructure/local-model-runtime.md) |
| Modify local LLM transport, model profiles or output contracts | [`infrastructure/llm-providers.md`](infrastructure/llm-providers.md), [`contracts/finding-evidence.md`](contracts/finding-evidence.md) |
| Change Autopilot, roles or task controls | [`domains/autopilot.md`](domains/autopilot.md), [`contracts/autopilot-roles.md`](contracts/autopilot-roles.md), [`decisions/005-sp4rk-autopilot.md`](decisions/005-sp4rk-autopilot.md) |
| Verify autopilot product, browser or selected local model | [acceptance scope](domains/autopilot.md#acceptance-scope), [`infrastructure/llm-providers.md`](infrastructure/llm-providers.md) |
| Modify HTTP replay logic | [`domains/fuzzing-engine/replayer.md`](domains/fuzzing-engine/replayer.md), [`contracts/engine-replayer.md`](contracts/engine-replayer.md) |
| Modify TLS/cert management | [`architecture/security-model.md`](architecture/security-model.md) |
| Change background operation or batch analysis lifecycle | [`contracts/api-engine.md`](contracts/api-engine.md) |
| Change startup wiring, background loops | [`contracts/cli-infrastructure.md`](contracts/cli-infrastructure.md) |
| Change the macOS host or bundled PostgreSQL lifecycle | [`infrastructure/desktop-runtime.md`](infrastructure/desktop-runtime.md), [`contracts/cli-infrastructure.md`](contracts/cli-infrastructure.md) |
| Change database schema | [`contracts/api-db.md`](contracts/api-db.md), [`contracts/engine-stores.md`](contracts/engine-stores.md), [`decisions/002-postgresql-persistence.md`](decisions/002-postgresql-persistence.md) |
| Add a new package/module | [`architecture/layers.md`](architecture/layers.md), [`META.md`](META.md) |
| Understand a design decision | [`decisions/`](decisions/) directory |
| Work with the frontend | [`architecture/frontend.md`](architecture/frontend.md), [`decisions/001-go-monolith-embedded-spa.md`](decisions/001-go-monolith-embedded-spa.md) |
| Modify configuration, `.env` file API | [`infrastructure/config.md`](infrastructure/config.md), [`contracts/cli-infrastructure.md`](contracts/cli-infrastructure.md) |

## Dependency Graph

```text
CLI composition → app.Runtime (ownership, admission, cancellation, draining)
       ├─ REST / MCP → narrow application capabilities → operations
       │                                      ├─ engine / crawler / gRPC ports
       │                                      └─ storage and analysis ports
       ├─ settings → shared config rules + atomic saved-file editor
       ├─ autopilot → Planner + RoleFactory + Recon/Fuzzer/Triage/Reporter
       │             └─ durable store + independent Stop latch
       ├─ proxy → recorder → atomic recording store
       └─ concrete SQL / replay / CA / artifact adapters

engine → corpus + mutate + anomaly + triage + shared traffic admission
triage → isolated-session replay port using shared model contracts
public campaign view → explicit controlapi DTO
```

See [`architecture/layers.md`](architecture/layers.md) for the implemented boundaries and lifecycle guarantees. Core management wire types are generated in [`contracts/control-api.openapi.json`](contracts/control-api.openapi.json), with a backend freshness check and frontend type generation.


## Directory Listing

### Meta
- [`META.md`](META.md) — Spec system rules, templates, conventions, update workflow
- [`INDEX.md`](INDEX.md) — This file (task → spec mapping, dependency graph, directory listing)
- [`WORKFLOW.md`](WORKFLOW.md) — Step-by-step development workflows for common tasks

### Architecture
- [`architecture/layers.md`](architecture/layers.md) — application boundaries, consumer-owned ports, runtime ownership and recursive import rules
- [`architecture/frontend.md`](architecture/frontend.md) — frontend state ownership, navigation, draft warnings and evidence presentation
- [`architecture/data-flow.md`](architecture/data-flow.md) — End-to-end request lifecycle: proxy → record → fuzz → triage → persist
- [`architecture/security-model.md`](architecture/security-model.md) — TLS interception, certificate generation, variable extraction safety

### Domains

**Traffic Capture** — Intercept, record, and normalize HTTP traffic
- [`domains/traffic-capture/README.md`](domains/traffic-capture/README.md) — Domain overview
- [`domains/traffic-capture/mitm.md`](domains/traffic-capture/mitm.md) — MITM proxy (CONNECT, TLS interception)
- [`domains/traffic-capture/recorder.md`](domains/traffic-capture/recorder.md) — Recorder interface, DBRecorder, JSONL recorder
- [`domains/traffic-capture/endpoint.md`](domains/traffic-capture/endpoint.md) — Path normalization, trie collapsing, Merger interface

**Fuzzing Engine** — Campaign orchestration, mutation, replay
- [`domains/fuzzing-engine/README.md`](domains/fuzzing-engine/README.md) — Domain overview
- [`domains/fuzzing-engine/engine.md`](domains/fuzzing-engine/engine.md) — Engine: campaign lifecycle, rate limiting, reproduce worker
- [`domains/fuzzing-engine/mutate.md`](domains/fuzzing-engine/mutate.md) — Mutation pipeline: URI, header, JSON, param, sequence, primitive
- [`domains/fuzzing-engine/replayer.md`](domains/fuzzing-engine/replayer.md) — HTTP replay, WorkerContext, variable substitution
- [`domains/fuzzing-engine/corpus.md`](domains/fuzzing-engine/corpus.md) — Seed loading, P50 baseline computation

**Single-File Domains**
- [`domains/anomaly-detection.md`](domains/anomaly-detection.md) — detector interface, detection rules and composition
- [`domains/triage.md`](domains/triage.md) — Dedup (signatures), confirmation, minimization (delta-debugging), severity scoring, OWASP categorization, vulnerability grouping, LLM-assisted analysis
- [`domains/campaign-management.md`](domains/campaign-management.md) — Campaign CRUD, status lifecycle, SSE streaming
- [`domains/recordings.md`](domains/recordings.md) — Recording import/export, tree, management
- [`domains/manual-browser-capture.md`](domains/manual-browser-capture.md) — Isolated test-browser capture, provenance and shutdown
- [`domains/autopilot.md`](domains/autopilot.md) — task foundation, scope/budgets, RoleFactory, Planner, Recon, Fuzzer, Triage, Reporter and public Workspace/REST/SSE/React recovery

### Contracts
- [`contracts/autopilot-roles.md`](contracts/autopilot-roles.md) — role schemas, delegation, task controls, scope and budgets
- [`contracts/finding-evidence.md`](contracts/finding-evidence.md) — provider-independent, bounded evidence preparation and REST/MCP analysis input
- [`contracts/control-api.openapi.json`](contracts/control-api.openapi.json) — Generated Control API wire contract
- [`contracts/cli-infrastructure.md`](contracts/cli-infrastructure.md) — CLI → config, DB, cert store wiring
- [`contracts/api-engine.md`](contracts/api-engine.md) — API → Engine boundary
- [`contracts/api-db.md`](contracts/api-db.md) — API → DB store interfaces
- [`contracts/proxy-recorder.md`](contracts/proxy-recorder.md) — MITM → Recorder interface
- [`contracts/engine-replayer.md`](contracts/engine-replayer.md) — Engine → Replayer, SessionReplayer interface
- [`contracts/engine-stores.md`](contracts/engine-stores.md) — Engine → DB store interfaces

### Decisions
- [`decisions/_template.md`](decisions/_template.md) — ADR template
- [`decisions/001-go-monolith-embedded-spa.md`](decisions/001-go-monolith-embedded-spa.md) — Go monolith with embedded React SPA
- [`decisions/002-postgresql-persistence.md`](decisions/002-postgresql-persistence.md) — PostgreSQL with sqlx and JSONB
- [`decisions/003-mitm-tls-interception.md`](decisions/003-mitm-tls-interception.md) — On-the-fly TLS certificate generation
- [`decisions/004-mutation-fuzzing-approach.md`](decisions/004-mutation-fuzzing-approach.md) — Mutation-based fuzzing pipeline
- [`decisions/005-sp4rk-autopilot.md`](decisions/005-sp4rk-autopilot.md) — accepted Planner-led sp4rk architecture and staged implementation
- [`decisions/006-host-verified-plan-preparation.md`](decisions/006-host-verified-plan-preparation.md) — narrow host-verified completion of pre-Start planning interactions
- [`decisions/007-user-approved-step-continuation.md`](decisions/007-user-approved-step-continuation.md) — explicit user continuation with immutable history and host-cloned pending dependencies
- [`decisions/008-host-verified-reporting-completion.md`](decisions/008-host-verified-reporting-completion.md) — reporting finish postcondition and required ready advice for new Workspace completion

- [`decisions/009-native-context-preflight.md`](decisions/009-native-context-preflight.md) — explicit model-specific final-wire context counting before inference admission

- [`decisions/010-task-planning-intent.md`](decisions/010-task-planning-intent.md) — immutable task intent, role-specific new identities and source-bound host reporting

### Infrastructure
- [`infrastructure/config.md`](infrastructure/config.md) — configuration sources, precedence and settings editor
- [`infrastructure/desktop-runtime.md`](infrastructure/desktop-runtime.md) — macOS host and managed PostgreSQL lifecycle
- [`infrastructure/llm-providers.md`](infrastructure/llm-providers.md) — Local inference via sp4rk: external and managed modes, fixed profiles, strict workflow contracts and bounded transport
- [`infrastructure/local-model-runtime.md`](infrastructure/local-model-runtime.md) — Managed model assets and local inference processes
- [`infrastructure/metrics.md`](infrastructure/metrics.md) — Prometheus collectors, availability and metric interpretation

### Utility
- [`utility/httputil.md`](utility/httputil.md) — HTTP helpers: hop-by-hop headers, LimitedBuffer, TeeReadCloser, request IDs, pending connections
- [`utility/report.md`](utility/report.md) — Aggregate summary: method/status/host breakdowns from recorded transactions

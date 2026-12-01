# WORKFLOW

This document describes step-by-step workflows for common development tasks in FFUUZZ. Follow the relevant workflow when making changes. Each workflow references the specs you should read before starting and the files you will likely modify.

Before starting any workflow, read [`META.md`](META.md) to understand spec conventions and [`architecture/layers.md`](architecture/layers.md) to understand the layer architecture. Use the [shared checks checklist](../docs/contributing.md#checks) to select Go, frontend, contract, database, product and native checks for the change.

---

## 1. Adding a New Anomaly Detector

### Read before starting
- [`domains/anomaly-detection.md`](domains/anomaly-detection.md) — detector interface and existing detectors

### Steps

1. **Define the detector type** in `internal/anomaly/`:
   - Use an existing detector such as `StatusCodeChangeDetector` as a reference
   - Implement the `Detector` interface: `Detect(ex, result, baseline, cfg) []AnomalyHit`
   - Add any new finding types to `internal/model/finding.go` if needed

2. **Register in MultiDetector**: Update `NewMultiDetector` to include the new detector.

3. **Add a setting if needed**: Declare it in `model.AnomalyConfig` and use it to control registration.

4. **Update shared validation**: Add campaign setting rules in `internal/operations/validate.go` so REST and MCP agree. API handlers decode transport input and map public responses; register changed wire fields and regenerate contracts as needed.

5. **Update the frontend**: If the detector has a user-facing setting, add it to the shared anomaly fields in `web/src/components/CampaignFields.tsx`.

6. **Write tests**: Add test cases in `internal/anomaly/detector_test.go` following the existing table-driven pattern.

7. **Run checks** from the [shared checklist](../docs/contributing.md#checks), including tests for changed frontend behavior.

---

## 2. Adding a New Mutation Strategy

### Read before starting
- [`domains/fuzzing-engine/mutate.md`](domains/fuzzing-engine/mutate.md) — mutation pipeline and existing strategies
- [`domains/fuzzing-engine/engine.md`](domains/fuzzing-engine/engine.md) — how the engine uses the pipeline

### Steps

1. **Create the mutator** in `internal/mutate/`:
   - Create a new file (e.g., `cookie_mutate.go`)
   - Implement `ExchangeMutator` interface
   - Return `MutationResult` with the mutated exchange and operator names

2. **Add a saved config field** in `model.MutationConfig` (e.g., `Cookies bool`). The pipeline consumes this shared type directly; do not add a mirrored mutation config or a field-copying adapter. Prepared runtime inputs, such as a loaded dictionary, belong in `mutate.PipelineResources`. Campaign API settings must not open arbitrary local file paths.

3. **Register in Pipeline**: Update `NewPipeline(cfg, resources)` to create the mutator and `Pipeline.Mutate` to call it (gated by the config field and intensity). Preserve defaults, operator filtering and order, and deterministic RNG behaviour.

4. **Update shared validation, API contracts and frontend** — same pattern as Adding a Detector; campaign rules belong in `operations`.

5. **Test the mutation contract**: verify applied changes and exact evidence, allowed skipped/no-op outcomes, budgets and deterministic RNG behaviour. Add fuzz coverage for input formats and boundary cases.

6. **Run checks** from the [shared checklist](../docs/contributing.md#checks), including tests for changed frontend behavior.

---

## 3. Adding a New API Endpoint

### Read before starting
- [`contracts/api-db.md`](contracts/api-db.md) — API → DB store interfaces
- [`contracts/api-engine.md`](contracts/api-engine.md) — API → Engine boundary

### Steps

1. **Define the handler** in the appropriate `internal/api/` file (e.g., `internal/api/recordings.go`):
   - Write a method on `*Server`
   - Follow the route-specific pagination contract; `s.parsePagination(c)` supplies legacy REST defaults and caps, not a universal rule for all list routes
   - Return errors via `errorResponse(c, status, code, msg)` or `s.internalError(c, code, err)`

2. **Register the route** in `internal/api/wire_contract.go`, under the appropriate `/api/v1` path. The shared catalogue registers runtime handlers and describes their public wire types. Regenerate OpenAPI with `go run ./cmd/controlapi`, then frontend types with `npm run generate:api` in `web/`; run the schema freshness checks.

3. **If it needs a new store method**:
   - Commands and common validation belong in the relevant `operations` service. Declare the narrow storage port at its actual consumer.
   - API-only query projections may own a narrow read interface in `internal/api`; do not route every read through the facade or add command authority to a query port.
   - Implement the port in `internal/db/` and wire it in CLI.
   - Write a DB test using `sqlmock`; use the disposable PostgreSQL fixture for transactional guarantees.

4. **Update the frontend**:
   - Add the API call function in `web/src/api/`
   - Create or update the page component in `web/src/pages/`
   - Add a route in `web/src/router.tsx` if it's a new page

5. **Write API handler tests** in `internal/api/`.

6. **Run checks** from the [shared checklist](../docs/contributing.md#checks), including tests for changed frontend behavior.

---

## 4. Changing Campaign Lifecycle

### Read before starting
- [`domains/campaign-management.md`](domains/campaign-management.md) — status lifecycle and API
- [`domains/fuzzing-engine/engine.md`](domains/fuzzing-engine/engine.md) — engine implementation
- [`contracts/engine-stores.md`](contracts/engine-stores.md) — engine store interfaces

### Steps

1. **Update the status constants and predicates** in `internal/model/campaign.go` and `internal/model/campaign_status.go`. Keep the shared start, stop, edit and terminal rules consistent.

2. **Update command validation and persistence** in `internal/operations/campaign_commands.go` and `internal/engine/`. Preserve expected-state checks and the active run identity in storage transitions.

3. **Check graceful shutdown and recovery** for the changed status, including `Engine.StopAll` and startup recovery of unfinished runs.

4. **Update the API**:
   - New endpoint handler(s) in `internal/api/campaigns.go`
   - Register routes and wire types in `internal/api/wire_contract.go`; regenerate OpenAPI and frontend types as in workflow 3, then check freshness.

5. **Update the frontend**: Status display, transition buttons, SSE event handling.

6. **Update DB** if new columns are needed (add a migration in `internal/db/migrations/`).

7. **Run checks** from the [shared checklist](../docs/contributing.md#checks), including tests for changed frontend behavior.

---

## 5. Modifying the MITM Proxy

### Read before starting
- [`domains/traffic-capture/mitm.md`](domains/traffic-capture/mitm.md) — proxy implementation
- [`domains/traffic-capture/recorder.md`](domains/traffic-capture/recorder.md) — recorder interface
- [`architecture/security-model.md`](architecture/security-model.md) — TLS interception details
- [`contracts/proxy-recorder.md`](contracts/proxy-recorder.md) — proxy → recorder contract

### Steps

1. **Modify proxy logic** in `internal/mitm/mitm.go`:
   - HTTP handling: `handleHTTP()`
   - HTTPS handling: `handleCONNECT()`

2. **If changing `TxRecord` fields**:
   - Update `TxRecord` struct in `internal/recorder/recorder.go`
   - Update `TxRecordToExchange()` and `ExchangeToTxRecord()` conversion functions
   - Update `DBRecorder.Record()` to populate new fields

3. **If changing the `Recorder` interface**:
   - Update both implementations (`DBRecorder`, file recorder)
   - Update MITM proxy callsites

4. **Add metrics** in `internal/metrics/` if the change introduces new observability needs.

5. **Write integration-level tests** in `internal/mitm/mitm_test.go` (use `httptest.Server` as upstream).

6. **Run checks** from the [shared checklist](../docs/contributing.md#checks), including tests for changed frontend behavior.

---

## 6. Modifying Database Schema

### Read before starting
- [`contracts/api-db.md`](contracts/api-db.md) — API store interfaces
- [`contracts/engine-stores.md`](contracts/engine-stores.md) — engine store interfaces
- [`decisions/002-postgresql-persistence.md`](decisions/002-postgresql-persistence.md) — PostgreSQL decision context

### Steps

1. **Add a migration** in `internal/db/migrations/` using the next version number and matching `.up.sql` and `.down.sql` files.

2. **Update database row types** in `internal/db/` and their mapping to application models. Add `db` tags to the row type. Change the application model or public response only if it needs to expose new data.

3. **Update store implementations** in `internal/db/`:
   - Modify SQL queries to include new columns
   - Update `sqlx.StructScan` destinations

4. **Update affected consumer-owned interfaces** in `operations`, execution components or narrow API query projections if method signatures change. Update CLI wiring and implementations together.

5. **Update tests**: Adjust the affected `sqlmock` expectations and use a disposable PostgreSQL database to check migration behavior.

6. **Test migration**: Run `./ffuuzz serve` configured for a fresh disposable database to verify migrations apply cleanly.

7. **Run checks** from the [shared checklist](../docs/contributing.md#checks), including tests for changed frontend behavior.

---

## 7. Adding a New Package

### Read before starting
- [`architecture/layers.md`](architecture/layers.md) — layer definitions and import rules
- [`META.md`](META.md) — spec creation guidelines

### Steps

1. **Determine the responsibility**: transport adapter, application service, execution component, shared contract or infrastructure. See [`architecture/layers.md`](architecture/layers.md).

2. **Create the package** under `internal/` with appropriate imports:
   - Define narrow ports where their consumers need them.
   - Keep shared data independent of transport and storage implementations.
   - Follow `architecture/layers.md` and extend recursive architecture checks when adding a new boundary.
   - Keep concrete dependency wiring in the CLI; transport handlers retain only the capabilities they use.

3. **Wire it in** `internal/cli/serve.go` if it needs initialization.

4. **Create the spec**:
   - If it's a new domain component: create a Domain Detail file (see [`META.md`](META.md) template)
   - If it's infrastructure: update relevant contract specs
   - If it adds a new boundary: update [`contracts/cli-infrastructure.md`](contracts/cli-infrastructure.md)

5. **Update INDEX.md** with the new spec file.

6. **Run checks** from the [shared checklist](../docs/contributing.md#checks), including tests for changed frontend behavior.

---

## 8. General Code Change Workflow

For changes that don't fit the workflows above:

1. **Read the relevant specs** from [`INDEX.md`](INDEX.md).
2. **Understand the layer** your change affects — check [`architecture/layers.md`](architecture/layers.md).
3. **Check contract specs** for any interface you're modifying.
4. **Make the change** following the patterns in existing code.
5. **Run applicable checks** from the [shared checklist](../docs/contributing.md#checks).
6. **Update specs** if the change affects documented behaviour, invariants, or interfaces.

## CI verification

The Tests workflow runs Go tests once with the race detector and atomic coverage,
plus `go vet` and the reachable vulnerability check. The Go job uses Ubuntu 24.04
and PostgreSQL 16 clients for backup/restore acceptance against the PostgreSQL 16
service. Its disposable `ffuuzz_fixes_acceptance` database is at 127.0.0.1. Set
`FFUUZZ_FIX_TEST_DSN` to that database and `FFUUZZ_REQUIRE_DB_TESTS=1` to make
missing DB configuration a failure instead of a skip. Optional physical replica
tests still require their separate standby configuration.

The frontend job installs locked dependencies, checks TypeScript, runs Vitest and builds production assets. The reusable coverage-badge workflow consumes the tested coverage artifact on push after both jobs succeed, without running tests again.

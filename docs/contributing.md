# Contributing to FFUUZZ

Follow the [README quick start](../README.md#quick-start) for tool versions,
local PostgreSQL and the first build.

## Development

- Run `make dev-backend` for the Go server and `make dev-frontend` in a separate terminal for Vite. Open `http://127.0.0.1:5173/ui/` for frontend development with HMR; Vite forwards API requests to the local backend. The backend's `http://localhost:8081/ui/` serves the last embedded build.
- Run `make build-frontend` to refresh the embedded assets. `make build-backend` rebuilds the Go binary with the current assets.
- For native macOS packaging and the bundled database, see the [desktop runtime guide](../specs/infrastructure/desktop-runtime.md).

## Checks

Choose checks for the changed behavior using this shared checklist. Commands
start at the repository root unless stated otherwise; unavailable prerequisites
and skipped acceptance scenarios must be reported separately from passed checks.

| Scope | Check | Requirements and coverage |
| --- | --- | --- |
| Go changes | `make test` | Go tests with the race detector; packages run serially. Database coverage requires the disposable fixture described below. |
| Frontend behavior | `cd web && npm test` | Vitest UI tests, separate from Go tests and lint. |
| Go or frontend code | `make lint` | Frontend API freshness, TypeScript and configured Biome checks, then golangci-lint for Go. Requires golangci-lint. |
| Control API wire changes | `go run ./cmd/controlapi -check` and `cd web && npm run check:api` | Check generated OpenAPI and frontend types after regeneration. Semantic constraints still need relevant tests. |
| Build or embedding changes | `make build` | Builds the production frontend and then the Go binary with those embedded assets. |
| PostgreSQL behavior | `make test` with `FFUUZZ_FIX_TEST_DSN` and `FFUUZZ_REQUIRE_DB_TESTS=1` | Use an explicitly disposable database; see [CI verification](../specs/WORKFLOW.md#ci-verification). |
| Built product and browser behavior | `make test-product` | Uses the disposable product database and optional Chrome configuration described below. |
| Native macOS behavior | [Desktop runtime verification](../specs/infrastructure/desktop-runtime.md) | Follow the checks relevant to the changed host, packaging or lifecycle behavior; compilation alone is not live application acceptance. |
| Documentation only | Verify claims, local paths and link targets | Compare claims and commands with their owning implementation or scripts; run applicable code checks if implementation changes too. |

Frontend formatting covers handwritten production TS/TSX automatically through
`web/biome.json`; tests and generated types keep their existing exclusions.
`CampaignDataset.tsx` is temporarily excluded while its UI integration is under
discussion. Use `npm run lint:format -- --write` from `web/` to format covered
files. Lint currently checks hook placement throughout production code and
exhaustive dependencies in `queries.ts`; TypeScript also checks unused locals
and parameters. These are scoped checks, not the full Biome recommended ruleset.
PostgreSQL integration tests use a disposable database, never a working user database. See
[CI verification](../specs/WORKFLOW.md#ci-verification) and the
[backup and restore test](backup-restore.md#synthetic-acceptance).
Use `make test-product` to exercise the built binary. Set
`FFUUZZ_PRODUCT_TEST_DSN` to the disposable product-acceptance database and
`FFUUZZ_TEST_CHROME` to the Chrome executable. Set
`FFUUZZ_REQUIRE_BROWSER_TESTS=1` to require the browser scenario.

## Repository contents

Commit source code, tests and fixtures, documentation and specifications,
dependency lockfiles, generated API contracts, and the required `third_party`
sources and licenses. Role `AGENT.md` profiles under
`internal/autopilot/roles/profiles/` are embedded build inputs.

Keep installation-specific `.env` files, runtime CA certificates and private
keys, database backups, captured traffic, model weights, caches, build output
and review archives outside commits. Ignore rules do not remove files already
tracked by Git; review the staged file list before publishing. Removing a local
runtime certificate from version control must preserve the working file and
existing trust.

## Change the code

- [Architecture and dependency rules](../specs/architecture/layers.md) explain package ownership and where to wire new services.
- [Development workflows](../specs/WORKFLOW.md) cover new mutators, detectors, routes, stores and UI changes.
- [Control API contract](../specs/contracts/control-api.openapi.json) describes the wire formats.
- [Configuration](../specs/infrastructure/config.md) and [database ownership and persistence](../specs/decisions/002-postgresql-persistence.md) cover overrides, migrations and recovery.

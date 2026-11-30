# FFUUZZ development guide

## References

- Find the relevant specification in [specs/INDEX.md](specs/INDEX.md); follow the [spec rules](specs/META.md) and [workflows](specs/WORKFLOW.md).
- Follow the [application boundaries](specs/architecture/layers.md) and [frontend state ownership](specs/architecture/frontend.md).
- See [README.md](README.md) for setup and [docs/contributing.md](docs/contributing.md#checks) for checks.

## Working rules

- Fix each guarantee at its owner. Reuse existing mechanisms; retain separate checks that protect different boundaries.
- REST/MCP use application capabilities. Consumers define narrow ports; CLI selects implementations. Preserve the dependency rules.
- Preserve existing callers and persisted data. Keep command identity, accepted-work ownership, cancellation, retry, persistence and shutdown guarantees.
- Keep form drafts, requests and subscriptions with their existing owners when reorganizing UI code.
- Follow the [Control API contract](specs/contracts/control-api.openapi.json), including route-specific pagination and empty responses. Regenerate and check contracts when wire types change.
- Test with isolated data. PostgreSQL integration requires an explicitly disposable database; report skipped or blocked checks separately from passes.
- Keep runtime settings, keys, recordings and model files private; see [repository contents](docs/contributing.md#repository-contents).
- Update affected specifications and links when behavior, contracts or file ownership change.

## Build and checks

```bash
make build
make test
(cd web && npm test)
make lint
```

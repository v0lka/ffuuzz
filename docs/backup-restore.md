# Offline backup and restore

This procedure creates one consistent copy of an FFUUZZ database, evidence files
and deployment configuration. It requires a maintenance window with all writers
stopped. Recording/report exports and process-restart recovery are not full
backups. No backup daemon or automatic retention policy is provided.

Restore the same FFUUZZ build and PostgreSQL major version first; perform any
application/schema upgrade only after checking the restored copy. Keep the
original backup immutable.

## 1. Prepare the private inventory

Identify the actual database and absolute filesystem roots from the deployment,
including its working directory. Do not infer effective settings from defaults
or from the redacted settings API.

Include:

- The complete FFUUZZ database: schema, migration ledger, domain data, operation
  receipts, retained inputs, quota rows and all Autopilot tables.
- Every file under the configured artifact root, retaining relative paths such
  as `<campaign_id>/<finding_id>.json`.
- The saved `.env` and a private record of environment/flag overrides. Record
  externally supplied secret references and files, including API TLS files and
  any PostgreSQL TLS dependencies. A saved `.env` alone is not the effective
  configuration.
- The configured CA's `ca.pem` and `ca.key` as a pair if preserving the MITM
  identity. Derived leaf certificates can be regenerated. With a deliberately
  new CA, client trust must be configured again; do not silently substitute one.

Managed model weights/runtime are a separate optional component. Historical
database reads do not require inference. Fully offline inference also requires
the compatible reviewed assets and their registration; `model.json` may contain
an absolute GGUF path outside the model cache. Do not copy running worker
process files, sockets or temporary keys. State explicitly whether model
readiness is included in the recovery objective.

Use a private staging directory (0700) and files accessible only to its owner
(0600). The dump and artifacts can contain credentials, not just the config and
CA key. Encrypt the complete copy using an authenticated, access-controlled
backup mechanism before moving it off the host. Do not publish secret values,
private-key bytes or raw dump contents in logs, tickets or a public manifest.

## 2. Stop writers and finish queued deletions

Stop all `serve`, HTTP/stdio MCP and proxy/recording processes using these roots,
and wait for shutdown/drain. Stop scheduled maintenance, settings writers and
any direct SQL/file writers too. The advisory lock below fences cooperating
FFUUZZ processes; it cannot stop an unrelated administrator's SQL session.

While the original artifact root is still available, finish any committed
artifact deletion queue:

```sh
ffuuzz storage -retry-artifact-deletions -apply
```

Use the original deployment's configuration and working directory for that
command. If it fails, stop here and resolve the pending cleanup. Deletion
receipts bind cleanup to the original absolute artifact root. This first
backup contract requires the queue to be empty; it does not rewrite these
receipts for a different host.

## 3. Hold the database owner lock

Use a private libpq service/passfile for connection details. The examples use
`ffuuzz_source`; substitute a service pointing to the intended source database.
Avoid a password-bearing URI in process arguments or shell history.

In a dedicated `psql` terminal:

```sh
psql 'service=ffuuzz_source' -X -v ON_ERROR_STOP=1
```

```sql
BEGIN;
DO $$
BEGIN
  IF NOT pg_try_advisory_xact_lock(7621766629001) THEN
    RAISE EXCEPTION 'FFUUZZ runtime still owns this database';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM schema_migrations)
     OR EXISTS (SELECT 1 FROM schema_migrations WHERE dirty) THEN
    RAISE EXCEPTION 'A clean migration ledger is required';
  END IF;
  IF EXISTS (SELECT 1 FROM history_artifact_deletions) THEN
    RAISE EXCEPTION 'Finish pending artifact deletions first';
  END IF;
END $$;
SELECT version, dirty FROM schema_migrations;
SHOW server_version;
```

Leave this transaction and connection open throughout the dump and file copy.
Do not run the application or maintenance in parallel. If the lock session
disconnects or the transaction aborts, discard the incomplete copy and repeat
the procedure after rechecking quiescence.

## 4. Capture one consistent bundle

In a second terminal, with PostgreSQL clients matching the server major:

```sh
umask 077
backup_bundle="$(mktemp -d)"
pg_dump 'service=ffuuzz_source' --format=custom --no-owner --no-privileges \
  --file="$backup_bundle/database.dump"
```

While the owner lock remains held, copy the inventoried artifacts, config,
launch overrides and CA pair into the private bundle. Preserve relative
artifact names. Reject escaping symlinks and special files rather than
following them out of an inventoried root. Check copy and dump exit statuses.

Write a private manifest containing:

| Field | Required content |
|---|---|
| Format and time | Bundle format version and UTC completion time |
| Application | Release/build identity and binary SHA-256; source digest when available |
| Database | PostgreSQL version, clean schema version and selected source identity |
| Files | Relative bundle path, byte length and SHA-256 for dump and copied files |
| Deployment | Original roots/working directory, overrides, external dependencies and destination remapping rules |
| Scope | Included/excluded model assets and recovery limitations |

Hashes detect incomplete or damaged copies; authenticate/protect the manifest
together with the backup. Re-read and verify every included file against it
before accepting the bundle. Finish with `COMMIT;` in the lock terminal, then
close it. Writers may restart once capture and verification are complete.

## 5. Restore into a clean destination

Keep destination writers stopped. Verify/decrypt a working copy of the bundle
and validate its manifest first. Provision an empty database and the intended
application owner. Cluster roles, tablespaces and external TLS/secret
dependencies are deployment prerequisites; the dump options intentionally do
not recreate source ownership or grants.

Point a separate private service, `ffuuzz_destination`, at that new database:

```sh
pg_restore --dbname='service=ffuuzz_destination' --exit-on-error \
  --single-transaction --no-owner --no-privileges \
  "$backup_bundle/database.dump"
```

**Use the full schema + data + post-data restore into an empty database.** Do
not first migrate the destination with FFUUZZ, use a data-only restore, disable
guards manually or force the migration ledger. Migration 049 rejects
application INSERTs carrying the private `history_frozen` marker. A normal full
`pg_restore` loads preserved rows before installing post-data triggers, then
restores those guards for subsequent writes.

Restore files into new private roots, with the intended ownership and
permissions. Rebind database/artifact/certificate paths explicitly in the
destination configuration. Resolve launch-time overrides too; copying old
absolute paths or replaying the original database URI is not relocation.
Preserve the CA pair/fingerprint when keeping the former trust identity.

## 6. Verify before admitting work

With source database/files unavailable to the destination, verify:

- Clean schema version and the expected application/PostgreSQL versions.
- Domain IDs and relationships, campaign/run counters, finding occurrences and
  retained operation keys/outcomes. Retrying a retained key must return its
  original receipt, not create work.
- Every READY artifact against its recorded path, size and SHA-256, then its
  finding/campaign identities. Missing and corrupt files are explicit failures.
- Logical quota accounting against restored rows, including generated reserves,
  and the separate control counters/limits. Do not reset accounting to hide a
  discrepancy.
- Effective settings, private file permissions and the intended CA fingerprint.

Only then start the same application build and permit new work. Normal startup
recovery can mark interrupted work uncertain/interrupted; a backup does not
promise automatic replay or exact resumption of target traffic.

## Synthetic acceptance

The opt-in test uses only temporary synthetic config/CA/artifact files and two
randomly named databases. The supplied parent database is used only as a
connection for CREATE/DROP DATABASE, without migrating or editing its schema.
The role needs CREATEDB and matching `pg_dump`/`pg_restore` on PATH.

```sh
FFUUZZ_FIX_TEST_DSN='postgres://ffuuzz_acceptance@127.0.0.1:55442/ffuuzz_fixes_acceptance?sslmode=disable' \
  go test ./internal/db -run '^Test(BackupRestoreAcceptanceDSNGuard|LiveBackupRestoreSynthetic)$' \
  -race -count=1 -v -timeout=4m
```

Without the explicit disposable DSN, the live test skips (or fails when
`FFUUZZ_REQUIRE_DB_TESTS=1`). It rejects alternate hosts/databases and
connection-option redirects. It checks owner-lock/pending-deletion refusal,
full dump/restore of frozen history, manifest hashes, independent roots,
receipts/relations/quotas, effective config and CA identity, plus missing/corrupt
artifact failures. The original synthetic database and roots are removed before
destination verification. No application server, target traffic or inference
is started. This acceptance does not establish a backup of real user data,
model readiness or ongoing disaster-recovery coverage.

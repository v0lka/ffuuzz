# Finding evidence preparation

## Overview

`operations` loads a published artifact and `triage` projects it into
`model.FindingEvidence`. The projection is a deterministic preparation step for
later ML/LLM work. Reading it requires no provider, model, agent, replay or training.
Its `ready` state means a candidate observation is available, not that a finding
is confirmed or that its security cause is known.

## Interfaces

```go
// internal/operations
func (s *Service) FindingEvidence(ctx context.Context, id string) (*model.FindingEvidence, error)
func (s *FindingService) CaptureFindingEvidence(ctx context.Context, id string, maxBytes int64) (*FindingEvidenceSource, error)
func (s *FindingService) VerifyFindingArtifact(ctx context.Context, expected ArtifactVerificationRequest) (*ArtifactVerification, error)
func (s *FindingService) PrepareFindingArtifact(ctx context.Context, expected ArtifactVerificationRequest) (*PreparedFindingArtifact, error)

type Analyzer interface {
    AnalyzeEvidence(context.Context, *model.FindingEvidence) (*model.LLMAnalysis, error)
}

// internal/triage
func BuildFindingEvidence(f *model.Finding, p *model.ArtifactPayload) *model.FindingEvidence
```

`GET /api/v1/findings/:id/evidence` returns the projection, including
`insufficient_evidence` and explicit limitations, even with analysis disabled.
Invalid IDs/findings use the normal 400/404 responses. Unpublished, invalid or
corrupt artifacts are rejected before preparation. This endpoint is read-only.

Autopilot part 8.1 uses the separate trusted `CaptureFindingEvidence` projection.
It loads a finding and its artifact receipt once and derives the safe view from
the same verified bytes, with a maximum read of 4 MiB. New Triage snapshots
require a READY receipt, recorded size/digest and matching payload identity;
missing, legacy or invalid evidence becomes an explicit unavailable state.
Private finding/artifact fields are retained only for local composition. The
model receives the safe projection and selected provenance fields, frozen in
one task-owned snapshot for at most 24 hours. The artifact's historical source
run stays distinct from the selected finding-occurrence run. This path performs
no replay or analysis-provider call and does not alter the existing REST reads.

Single REST analysis, campaign batch analysis and MCP `analyze_finding` use the
same `operations.Service.AnalyzeFinding` preparation path. Insufficient evidence
returns `INSUFFICIENT_EVIDENCE` (REST 422 or a failed MCP operation), without an
analyzer call or analysis persistence. Disabled analysis still returns
`LLM_DISABLED`. Existing providers are unchanged; preparation adds no model.

### Strict artifact integrity verification (8.3.2.1)

The separate local `VerifyFindingArtifact` capability accepts expected canonical
finding/artifact/campaign/historical-artifact-run UUIDs, an exact positive size
up to 4 MiB and a lowercase 64-hex SHA-256. It accepts no caller path. Expected
values are supplied explicitly; the verifier itself does not select task sources.
Part 8.3.2.2 separately pins expected size in immutable evidence/attempt metadata.

Before file I/O, one finding read must match every expected association, including
its historical run and artifact ID. One artifact receipt read must match the
expected ID, finding, size and digest, and have explicit READY state. Legacy
missing metadata, source substitution and missing sources do not trigger another
lookup or a replacement. The existing confined `artifactio.ReadVerifiedLimit`
path checks actual byte length and digest under that same bound, rejecting
escaping paths/symlinks, special files and oversized contents.

Those verified bytes must contain one UTF-8 JSON object with schema_version 2
and exact finding_id/campaign_id/run_id values. The identity reader rejects
missing/null identities, duplicate top-level keys (including escaped equivalents),
case aliases of identity fields, trailing documents, over 64 top-level fields
or top-level keys over 128 bytes. Other fields and nested contents remain opaque;
this is not full payload validation or a check of execution suitability.

Success returns only `ArtifactVerification`: the checked identifiers, byte size,
digest and schema version. No paths, finding details, payloads or raw bytes escape
through the result. Fixed error codes/messages omit storage text/private content;
cancellation/deadline errors remain recognizable. The operation does not mutate
sources, enqueue work, install a runner/tool or grant task authority. It does not
retain immutable bytes or guarantee that sources remain available after return.
Existing evidence, preview and download behavior is unchanged.

### Verified size projection (8.3.2.2)

`FindingEvidenceSource.ArtifactSizeBytes` is local-only (`json:"-"`). It becomes
positive only when the already-read bytes pass the strict identity envelope and
the captured finding has exact nonempty artifact/run associations matching the
receipt/payload. Scalar finding and receipt identity are copied across lookups.
No file or storage port is read again. Older or ambiguous envelopes preserve
their existing evidence state with size zero. CLI may project the verified size
as optional `artifact_size_bytes` into a new immutable safe snapshot; existing
snapshots with no size remain unchanged even if live sources later change.

### Private immutable artifact preparation (8.3.2.4)

The new local `PrepareFindingArtifact` reuses the strict verifier's single
bounded source read and additionally validates full typed content from those
same bytes. It does not verify and reopen a file. `PreparedFindingArtifact`
retains the exact private bytes in an unexported string; callers can observe
only a copied `ArtifactVerification`. Its JSON and formatting redact content,
and no raw input/path accessor or execution port is exposed.

Strict preparation applies only to this new capability. Existing evidence,
downloads and envelope-only metadata verification keep their prior behavior.
Structural validation, bounds and CLI journal binding are documented in the
[role contract](autopilot-roles.md#private-immutable-input-preparation-8324).
Prepared inputs live only in caller-owned memory, without persistence/cache,
and remain unchanged after later source edits or deletion. This is not a claim
that controlled comparisons or execution permissions have passed. No model,
replay, task mutation or role/transport exposure is added.

Part 8.3.2.5 separately adds a trusted synchronous consumer through
`FindingService.ReproducePrepared`: a fresh private typed copy travels to the
existing evaluator under complete task admission. It does not reopen sources,
add a raw input getter or expose preparation through roles/REST/MCP. See the
[delivery contract](autopilot-roles.md#prepared-input-delivery-to-the-existing-evaluator-8325).

## Data flow and provenance

1. Load the finding and artifact row. Check the row's association, publication,
   local path, recorded size and SHA-256 using `ReadPublishedArtifactData`.
   Legacy rows without publication/digest metadata retain existing read behavior.
2. Check any finding/campaign identifiers present in the payload against the
   requested finding. Select `matched_exchange_index`, falling back only to
   `finding.details.exchange_index`, before any redaction or preview slicing.
   An invalid index never selects another exchange.
3. Project the candidate request and response with source JSON paths and original
   indices. Restore the original request from the matching control session;
   sequence mutations use `sequence_criterion.control_index`.
4. Live observations come from typed timeout/server-error/formal samples. Prefer
   the reduced proof for a minimized request; otherwise use finding details,
   falling back to artifact criteria if the finding carries no proof. Every
   sample identifies its actual source, run, role, outcome, status and duration.
5. Recorded control-session responses are excluded: they are historical seed
   responses, not live measurements. Missing full live control bodies stay
   explicit. Captured server-error snippets are always partial captures.
6. A minimized candidate has no directly attached response. Its original
   candidate response may appear separately only with a valid retained-index
   mapping. Original findings and stale attached responses cannot substitute for
   the reduced candidate's proof.

## Redaction and bounds

The projection omits raw HTTP values by default. Requests retain known methods,
path-segment/query-parameter counts and a fixed vocabulary of header names.
JSON bodies retain types and selected generic field names; all scalar values and
arbitrary field names are omitted. Raw paths, URLs, query values, header values,
mutation payloads, previous model output and arbitrary message text are excluded.
Body diagnostics contain only fixed literal markers (for example `sql syntax`),
not complete errors, stack traces or reflected input. Markers are observations,
not vulnerability classifications.

- Body decoding: at most 64 KiB; oversized/invalid/binary/missing captures have
  explicit states. Capture truncation is retained, and partial JSON is not parsed
  as a complete document.
- JSON shape: depth at most 12, 128 nodes and 4 KiB of serialized output.
- Live samples: at most 60, with `sample_limit` when more are present.
- Provider prompt preflight includes the new typed evidence, with the existing
  128 KiB limit and an additional 4,096-node traversal bound before JSON escaping.
- Ordinary artifact previews omit bodies and retain at most eight exchanges.
  MCP previews and redacted reports replace nonempty raw query strings with a
  fixed marker because parameter names can also contain opaque secrets.
- Public campaign and formal replay configuration retain detector flags,
  numeric thresholds and HTTP status selections. Literal rule inputs, JSON
  Pointers and XML callback URLs stay in private configuration and replay data.

## Invariants

- Preparation never changes stored findings, formal status, severity or artifacts.
- A finding's status metadata alone never makes evidence ready.
- Missing controls never imply a healthy comparison or a zero baseline.
- Captured free-form HTTP values stay local; only the documented projection crosses the boundary.
- REST and MCP reject missing evidence before calling an analyzer.
- Tests use in-process stubs and local HTTP fixtures; no real model is required.

## Related

- [`../domains/triage.md`](../domains/triage.md) — existing analysis orchestration
- [`../infrastructure/llm-providers.md`](../infrastructure/llm-providers.md) — existing provider adapters
- [`../architecture/layers.md`](../architecture/layers.md) — model and consumer-owned interfaces

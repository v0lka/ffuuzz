# Finding triage

Triage gives a detector hit a stable identity, checks whether the mutation reproduces it against fresh controls and minimizes applicable confirmed cases. Severity, OWASP categories and grouping help reviewers navigate the results. Human reviews and LLM assessments are separate records.

## Identity and publication

The engine derives a signature from the finding type, normalized endpoint and candidate input. Request body hashing canonicalizes JSON keys while preserving values. Signatures can also include the generated preparation prefix, an ordered extraction policy digest and a sequence criterion. This lets distinct preparation and extraction policies produce distinct identities without hashing fresh session values.

The engine checks the signature within the campaign and records occurrences against individual runs. Controlled findings distinguish unconfirmed candidates from confirmed evidence, so an earlier candidate cannot suppress a later controlled confirmation. Formal status, reproducibility and severity are persisted with the finding. Replay evidence follows the artifact publication contract.

## Controlled confirmation

[`findingVerifier`](../../internal/engine/confirmation.go) selects a check based on the finding.

| Check | What it compares |
|---|---|
| `ConfirmTimeout` | The saved timeout phase and fresh observations of the candidate and control. |
| `ConfirmServerError` | The candidate's exact 5xx status and fresh controls on the current target. |
| `ConfirmFormal` | The exact detector rule or sequence criterion against fresh before and after controls. |

Each observation uses [the isolated replay port](../../internal/triage/replayer_iface.go). Cookies, extracted values and stateful bindings start fresh for that observation. An ordinary control restores the original target request with the same preparation prefix. An explicit sequence criterion can identify a separate control position.

The evidence distinguishes reproduction from an inconclusive or incomplete comparison. A capture failure, an unsent request or an interrupted comparison cannot establish that the target behaved normally. The engine can retain a candidate when a controlled check cannot confirm it.

## Controlled minimization

[`MinimizeControlled`](../../internal/triage/controlled_minimize.go) is used when minimization is enabled and the criterion has already reproduced. It uses bounded comparisons and time. The search can remove preparation from both sides of the comparison and simplify the candidate request. It retains the first step, the target identity and the control request. Sequence cases preserve their semantic criterion.

A candidate reduction is accepted only when the same criterion still reproduces. A final reserved comparison validates the reduced result before publication. The retained record connects the reduced case with its original session and control.

## Severity, grouping and human review

[`ScoreSeverity` and `CategorizeFinding`](../../internal/triage/triage.go) use finding details, endpoint and mutation context. Reproduction evidence can update the formal assessment. [Grouping](../../internal/triage/grouping.go) uses diagnostic evidence and normalized endpoint context within a campaign. A human review can record its own disposition and priority.

Finding list and detail reads include an optional `human_review` summary of the
latest saved revision: `revision`, `label` and optional `priority`. The summary
is projected from immutable review history and is never written into the formal
finding. Missing history has no summary; an explicit `unknown` review remains a
saved review. A latest revision without priority clears the displayed priority;
zero remains an assigned priority. The summary omits author, free-form notes and
reviewed feature snapshots. Existing history and dataset rules are unchanged.

Global and campaign finding lists accept `severity`, `review_label` and
`review_priority` filters. Storage applies the same latest-revision selection
before pagination, also for findings export. Human review does not require
offline ML training or enable the paused CampaignDataset interface.

## LLM analysis

`operations.AnalysisService` prepares bounded, redacted evidence from verified artifacts. `LLMTriager.AnalyzeEvidence` passes it to a configured provider and validates its structured result. The analysis history retains the model and prompt identity. The assessment is advisory and does not change formal status or severity.

Batch analysis creates a durable job with item-level progress, cancellation and explicit retries. Use `POST /api/v1/campaigns/:id/analyze` to submit it and read its status from the analysis job endpoints. Saved results remain readable with the model disabled.

## Related

- [Detector evidence](anomaly-detection.md)
- [Evidence preparation and redaction](../contracts/finding-evidence.md)
- [Engine storage and replay artifacts](../contracts/engine-stores.md)
- [LLM transport and output contracts](../infrastructure/llm-providers.md)

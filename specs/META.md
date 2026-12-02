# META

## Purpose

This spec system gives AI coding agents deterministic, up-to-date context about FFUUZZ's intended behaviour, interfaces, and architectural decisions. Agents should consult specs before making structural changes — the specs tell them *what the code is supposed to do*, so they don't have to reverse-engineer intent from implementation.

This document defines the rules all other spec files follow. Every agent working in this repository should read it first.

## File Organization

Use [INDEX.md](INDEX.md) for the directory and task map, and
[WORKFLOW.md](WORKFLOW.md) for development steps. Place a specification according
to its purpose.

| Directory | Purpose |
| --- | --- |
| `architecture/` | Guarantees and boundaries that span the application |
| `domains/` | Behavior and invariants of individual features |
| `contracts/` | Interfaces and data exchanged between components |
| `decisions/` | Accepted decisions, their rationale and alternatives |
| `infrastructure/` | Configuration and runtime infrastructure |
| `utility/` | Shared helper behavior |

## Layer Architecture

The canonical dependency, composition and lifetime rules live in
[`architecture/layers.md`](architecture/layers.md). Dependency directions are
checked recursively by `internal/app/architecture_test.go`. Consult that
specification before changing imports, consumer-owned ports or runtime ownership. Cross-page frontend state
and navigation guarantees live in [`architecture/frontend.md`](architecture/frontend.md).

## Spec Types and Templates

### 1. Architecture Spec (`architecture/*.md`)

Documents a system-level concern that spans multiple domains or layers.

**Template:**

```markdown
# Title (short, descriptive)

## Overview
One paragraph explaining what this concern is about and why it matters.

## Diagram
ASCII diagram showing the flow or relationships.

## Components
List of packages, modules, or logical components involved, with their roles.

## Invariants
- Statement of guaranteed behaviour (format: "X always happens before Y", "Z is never null")
- Each invariant must be falsifiable

## Anti-patterns
- Common mistakes specific to this codebase
- What NOT to do and why

## Related
- [`specs/architecture/other.md`] — short description
- [`specs/domains/something.md`] — short description
```

### 2. Domain README (`domains/<name>/README.md`)

Overview of a domain with multiple components. Each component gets its own detail file.

**Template:**

```markdown
# <Domain Name>

## Overview
One sentence about the domain's responsibility. 2–3 sentences explaining the problem it solves and how.

## Key Files

| File | Role |
|------|------|
| `internal/foo/foo.go` | What this file does |

## Core Types

\```go
// Type definition from actual code
\```

## Flow
ASCII diagram showing the happy-path flow through the domain.

## Components
List of sub-component spec files in this domain directory.

## Invariants
- Falsifiable statement
- Falsifiable statement

## Configuration
Relevant config keys, env vars, and their effects.
```

### 3. Domain Detail (`domains/<name>/<component>.md`)

Deep-dive into a single component within a domain.

**Template:**

```markdown
# <Component Name>

## Responsibility
One sentence.

## Key Types

\```go
// Interface or struct definition
\```

## Public API

### `FunctionName(args) (returns)`
What it does. When to call it.

### `MethodName(args) (returns)`
What it does. Preconditions. Side effects.

## Internal Flow
ASCII or numbered-step diagram tracing the main execution path through the code.

## Invariants
- Falsifiable statement

## Dependencies
| Package | Used for |
|---------|----------|
| `internal/foo` | Why |

## Edge Cases
- Scenario → expected behaviour
```

### 4. Contract Spec (`contracts/<sender>-<receiver>.md`)

Documents the interface boundary between two layers/modules.

**Template:**

```markdown
# <Sender> → <Receiver>

## Overview
Which layer consumes which, and why.

## Interfaces

\```go
// Interface definition from actual code (sender-side)
\```

## Implementations
| Package | Type | Notes |
|---------|------|-------|
| `internal/db` | `db.CampaignStore` | PostgreSQL-backed |

## Initialization
How the interface is wired at startup. Reference the file and line.

## Data Flow
ASCII or step-by-step showing how data crosses this boundary.

## Breaking Change Checklist
- [ ] Are all implementations updated?
- [ ] Are callers compatible with new signatures?
- [ ] Is error handling maintained?
```

### 5. ADR (`decisions/NNN-title.md`)

Use the [Architecture Decision Record template](decisions/_template.md).

## Conventions

### Invariants

Invariants are **affirmative, falsifiable statements** about guaranteed behaviour:
- "X always happens before Y"
- "Z is never null when W is true"
- "A is called at most once per request"

Not observations ("we use X for Y") or aspirations ("we should do X"). Invariants must be verifiable by reading the code or tests.

### Terminology

| Term | Definition |
|------|------------|
| **Recording / Session** | A set of independent HTTP examples or an explicitly ordered scenario. Model type: `model.RecordingSession`. |
| **Exchange** | A single request/response pair within a recording. Model type: `model.Exchange`. |
| **Campaign** | A saved fuzzing configuration and input selection. Model type: `model.Campaign`. |
| **Campaign run** | One execution of a campaign with its own input identity, configuration snapshot, seed and outcome. Model type: `model.CampaignRun`. |
| **Seed** | A recording session used as input to the fuzzing engine. Workers mutate exchanges from seeds. |
| **Baseline** | A control observation or aggregate used for comparison. Captured traffic metadata is advisory; comparative detection uses live controls, and persisted baseline history has separate freshness rules. |
| **Finding** | A confirmed or unconfirmed anomaly discovered during fuzzing. Model type: `model.Finding`. |
| **Artifact** | A JSON file containing the full payload to reproduce a finding. Stored in the artifact directory. |
| **Endpoint** | A normalized HTTP path pattern (e.g., `/api/users/{_}`). Path parameters are collapsed to `{_}`. |
| **MITM Proxy** | The man-in-the-middle HTTP/HTTPS proxy that intercepts traffic for recording. Implementation: `internal/mitm`. |
| **Control API** | The REST API for managing recordings, campaigns, and findings. Implementation: `internal/api`. |
| **Worker** | A goroutine that continuously takes seed tasks, mutates them, replays them, and detects anomalies. |
| **Triage** | The process of confirming, deduplicating, and minimizing findings. Implementation: `internal/triage`. |
| **Reproduce Worker** | A background goroutine that picks up enqueued reproduce jobs and replays the finding N times. |

### Cross-References

Resolve Markdown file links relative to the directory containing the document,
not the repository root. For example, from this file use
[layers.md](architecture/layers.md) or [campaigns.go](../internal/api/campaigns.go).
From `specs/domains/fuzzing-engine/`, a source link starts with `../../../internal/`;
from `docs/`, it starts with `../internal/`.

Keep example-only link syntax inside code spans. Standard Markdown file targets
do not use editor-specific `:line` suffixes; state the relevant symbol or line
in prose when needed. When a historical source is removed, retain its path as
code and identify a verified Git revision instead of leaving a broken live link.

### Key Files: Path Verification

All file paths listed in "Key Files" tables must point to actual files in the repository. Verify each path before committing a spec.

## Update Rules

### When to Update a Spec

| Trigger | Action |
|---------|--------|
| Adding a new package/module | Create domain detail or decide if it fits existing domain. Update domain README. |
| Changing an interface | Update the contract spec. Update all domain specs referencing that interface. |
| Adding a new layer dependency | Update `architecture/layers.md`. |
| Changing the startup wiring | Update `architecture/data-flow.md` and relevant contract specs. |
| Making a structural architectural decision | Create a new ADR in `decisions/`. |
| Renaming or moving a package | Update all spec files referencing it. Verify cross-references. |

### Before Merging a Spec Change

- [ ] All cross-references resolve to existing files
- [ ] All "Key Files" paths point to actual source files
- [ ] Invariants are stated affirmatively and are falsifiable
- [ ] ASCII diagrams align in monospace (no jagged edges)
- [ ] No stale terminology (check the glossary)

### Spec Versioning

Specs do not have version numbers. They are living documents that always reflect the current state of the codebase. The git history provides versioning — use `git log -- specs/` to see what changed and when.

## Relationship to Other Documentation

- **`README.md`** — project overview for humans. Less detailed than specs, more marketing-oriented.
- **`docs/`** — user and contributor guides, backup and restore procedures, and example alert rules.
- **`specs/`** — agent-oriented system documentation. Deterministic, structured, code-derived.
- **`AGENTS.md`** — repository conventions for coding agents.

When information exists in both `docs/` and `specs/`, specs are authoritative for agents because they are code-derived and maintained alongside code changes.

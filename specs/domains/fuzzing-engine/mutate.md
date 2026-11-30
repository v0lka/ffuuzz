# Mutation Engine

## Responsibility

Applies mutation strategies to HTTP exchanges to generate fuzzing test cases. Includes URI mutations (path segments, query params, encoding), header mutations, JSON body mutations, parameter injection, byte-level primitives, and sequence-level mutations. Mutations are applied probabilistically based on configured intensity.

## Key Types and configuration

`model.MutationConfig` is the canonical saved configuration. `NewPipeline(cfg
model.MutationConfig, resources PipelineResources) *Pipeline` consumes it directly.
There is no mirrored `mutate.Config` or field-copying adapter. Prepared runtime
resources stay separate from API settings:

```go
type PipelineResources struct {
	Dictionary *Dictionary
}

type MutationResult struct {
	Exchange  model.Exchange
	Operators []string // names of applied mutation operators for reproducibility
	Status    MutationStatus
	Reason    string
	Changes   []MutationChange
}
```

`MutationStatus` is `applied`, `skipped`, `no_op` or `generation_error`.
Applied results carry exact `Changes`; other outcomes retain the input and an
explicit reason. The consumer-owned `ExchangeMutator` returns this complete result.
The engine supplies a prepared dictionary through `PipelineResources`; campaign
API settings do not permit arbitrary local dictionary paths. See
`internal/engine/run_mutations.go` and `internal/mutate/catalog.go` for wiring and
operator selection. XML, multipart, GraphQL, auth, CORS, encoding, grammar,
schema-aware and prepared LLM mutations join the classes outlined below.

`internal/mutate/graphql.go` applies GraphQL mutations to HTTP requests;
`internal/mutate/graphql_parser.go` parses bounded executable documents while
preserving byte offsets. Both remain part of the same mutator package.

## Mutation Classes

### URI Mutator (`URIMutator`)
Mutates the request URL path and query string:
- **Path segment removal**: drops one or more path segments
- **Path segment duplication**: duplicates a path segment
- **Path segment replacement**: replaces a segment with fuzz strings
- **Query parameter injection**: adds, removes, or modifies query parameters
- **Reserved characters**: injects `/#?%&` into paths and queries
- **Encoding mutations**: double-encoding, case variations of percent-encoded chars
- **Slash manipulation**: trailing slashes, double slashes, `./` segments

### Header Mutator (`HeaderMutator`)
Mutates HTTP request headers:
- **Add headers**: injects common attack headers (X-Forwarded-For, Content-Type overrides, etc.)
- **Remove headers**: drops authentication or content headers
- **Duplicate headers**: sends the same header multiple times
- **Long header values**: injects very long strings (up to MaxHdrLen)
- **Conflicting headers**: sends headers with contradictory values
- **User dictionary**: replaces header values with entries from the prepared `PipelineResources.Dictionary`

### JSON Body Mutator (`JSONMutator`)
Mutates JSON request bodies (only when Content-Type is JSON):
- **Type substitution**: replaces string ↔ number ↔ boolean ↔ null ↔ array ↔ object
- **Object key manipulation**: adds, removes, renames keys
- **Array mutations**: removes elements, duplicates elements, changes element types
- **Boundary values**: sets numbers to 0, -1, MaxInt, MinInt, NaN-ish values
- **Deep nesting**: adds deeply nested objects
- **String injection**: replaces string values with fuzz strings (XSS, SQLi, path traversal, null bytes, etc.)

### Param Mutator (`ParamMutator`)
Injects additional HTTP parameters:
- Query string parameters with fuzz payloads
- URL-encoded form body parameters
- Multipart parameter injection
- Duplicate parameter injection

### Sequence Mutator (`SeqMutator`)
Mutates the ordering of exchanges within a session:
- **Drop exchanges**: removes one or more exchanges from the sequence
- **Duplicate exchanges**: repeats an exchange multiple times
- **Swap exchanges**: reverses the order of two exchanges
- **Reorder**: randomly shuffles sequences (when multiple exchanges exist)

### Primitive Mutator (`PrimitiveMutator`)
Low-level byte manipulations applied to request bodies:
- **BitFlip**: flips random bits in the body
- **ByteFlip**: flips random bytes
- **Arithmetic**: adds/subtracts small values from bytes
- **InterestingReplace**: replaces bytes with "interesting" values (0x00, 0xFF, boundary values)
- **BlockInsert**: inserts blocks of bytes
- **BlockDelete**: deletes blocks of bytes
- **BlockDuplicate**: duplicates blocks of bytes
- **Splice**: combines two body segments

## Pipeline Execution

`Pipeline.Mutate(ex, rng, intensity)` selects enabled/applicable candidates from
canonical settings. A missing RNG or nonpositive/NaN intensity returns skipped;
intensity above one is capped. Each candidate applies the configured adaptive
multiplier. By default candidate order is shuffled and the first successful
mutation is returned; `CombineMutations` permits compatible composition.

A body rewrite prevents another body rewrite from erasing its evidence.
Successful candidates must satisfy the resolved request limits; an oversized
candidate is rejected intact. The pipeline returns the original input with an
explicit outcome when nothing applies. There is no unconditional primitive
fallback. Applied results already contain operator names and exact changes.

### Adaptive intensity

The pipeline accepts an optional callback via `SetIntensityCallback(fn)` that returns a multiplier for each operator prefix. When set, the effective probability for each class is `intensity * multiplier`. When nil (default), static intensity is used. The engine wires this callback to an `IntensityTracker` that adjusts multipliers based on per-operator productivity (see [engine.md](engine.md)).

### Dictionary

The `Dictionary` type (`internal/mutate/dictionary.go`) provides:

- **Global entries**: header values applicable to all endpoints
- **Per-endpoint entries**: header values scoped to specific endpoint patterns, populated via `ExtractFromTraffic`
- **Case-insensitive headers**: all header lookups are normalized to lowercase
- **File loading**: JSON dictionaries via `NewDictionaryFromFile` and `LoadFromFiles`
- **Traffic extraction**: `ExtractFromTraffic(sessions)` collects unique header values from recorded traffic, filtering out common Content-Types, User-Agents, and internal HTTP headers. Automatic sampling retains at most 64 values per endpoint/header, 8,192 values and 4 MiB in total; a sampled value is at most 8 KiB. Explicit dictionaries are independent of these sampling bounds
- **Concurrent access**: safe for use from multiple worker goroutines via `sync.RWMutex`

## Fuzz Strings

`fuzzStrings` in `internal/mutate/mutate.go` is the source of truth for shared
string payloads. It includes empty/overflow, XSS, SQL, LDAP/Log4Shell, template,
path, header, Unicode, XXE, SSRF, command and prototype-pollution probes. Default
callback names use reserved `.invalid` domains. Do not maintain a second copied
payload list or fixed entry count in this spec.

## Size Enforcement

Resolved request limits bound URL, headers and body. `withinSizeLimits` validates
the candidate without truncating or rewriting its bytes. An over-budget candidate
is discarded, preserving the relationship between request bytes and mutation
evidence. `RequestLimits()` exposes the immutable policy for replay wiring.

## Invariants

- Identical inputs, frozen settings/resources and initial RNG state produce the same mutation result and subsequent RNG state.
- Applied results contain the changed request, operators and exact change evidence.
- Skipped/no-op/generation-error outcomes are valid; callers must not count them as an applied mutation.
- Nonpositive intensity or a missing RNG skips mutation; primitive mutation is an explicitly enabled candidate.
- Candidate budget checks do not truncate output or silently alter change evidence.
- A prepared LLM plan is applied locally; workers do not call a model per mutation.

## Dependencies

| Package | Used for |
|---------|----------|
| `internal/model` | `Exchange`, `RequestData` |

## Edge Cases

- Empty or unsupported input may return no-op/skipped with a reason.
- Non-JSON requests are not forced through JSON mutation.
- Single-exchange sequences can legitimately have no applicable reordering.
- Zero intensity skips; it does not trigger a primitive fallback.
- Oversized generated candidates are rejected instead of clipped.

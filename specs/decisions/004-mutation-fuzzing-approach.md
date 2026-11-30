# ADR-004: Mutation-Based Fuzzing Approach

## Status
Accepted

## Context
FFUUZZ needs to generate test cases that can discover security vulnerabilities in web APIs. Common approaches include: (1) grammar-based fuzzing (generate inputs from a formal grammar), (2) mutation-based fuzzing (mutate valid inputs), (3) generation-based fuzzing (generate inputs from scratch using heuristics), or (4) symbolic execution (analyze code paths).

The tool's primary input is recorded HTTP traffic — valid, real-world API interactions captured through the MITM proxy. This provides a corpus of valid requests that can serve as mutation templates.

## Decision
Use mutation-based fuzzing where seed HTTP exchanges are mutated using multiple strategies organized in a pipeline. Exchange mutation classes are selected probabilistically based on configured intensity and enabled operators. Session sequence mutations separately change the ordering of exchanges.

**Mutation strategies** are organized into independent classes that can be enabled/disabled per campaign:
- URI mutations: path segments, query params, encoding, reserved chars
- Header mutations: add/remove/duplicate/long/conflicting headers
- JSON body mutations: type substitution, key manipulation, boundaries, injection
- Parameter injection: fuzz strings in query/form params
- Sequence mutations: drop/duplicate/swap/reorder exchanges
- Primitive mutations: bitflip, byteflip, arithmetic, block ops, splice

Each mutation uses a deterministic RNG seeded from the task's mutation seed for reproducibility.

### Current implementation clarification

The original primitive-fallback guarantee is superseded by the explicit
[mutation outcome contract](../domains/fuzzing-engine/mutate.md#key-types-and-configuration).
Only an `applied` result represents a change. `skipped`, `no_op` and
`generation_error` retain the input with a reason; disabled operators,
inapplicable inputs and size budgets must not be bypassed to force a mutation.

The initial traffic-only scope has also expanded: OpenAPI import can generate
seed recordings for unvisited endpoints, and opt-in schema-aware and grammar
operators supplement the original classes. These capabilities do not imply
unrestricted endpoint discovery or full knowledge of application semantics.
See [recording import](../domains/recordings.md) and the
[current mutation specification](../domains/fuzzing-engine/mutate.md).

## Consequences

### Positive
- Leverages real traffic as mutation templates — mutations stay within realistic API structure
- Mutation-based approach produces fewer invalid requests than grammar-based or generation-based approaches
- Deterministic RNG enables reproducibility — a finding can be reproduced with the same mutation seed
- Pipeline architecture makes it easy to add new mutation strategies
- Per-class enable/disable + intensity control gives users fine-grained configuration
- Explicit outcomes distinguish applied mutations from legitimate unchanged inputs

### Negative
- Coverage depends on the selected seed inputs; recorded traffic and generated OpenAPI seeds cover only their selected endpoints
- Mutation quality depends on seed traffic diversity — limited traffic = limited fuzzing surface
- Primitive byte-level mutations may produce invalid HTTP that the replayer rejects
- Inherits any bias in the recorded traffic (e.g., over-represented endpoints get more testing)
- Schema-aware operators can target supplied parameter hints, but do not infer full application semantics

## Alternatives Considered

These alternatives record the initial scope decision. The later opt-in grammar
operators and OpenAPI seed import supplement mutation-based execution; they do
not replace the pipeline with a general grammar-only or generation-only engine.

- **Grammar-based fuzzing (e.g., from OpenAPI spec)**: Would provide better structural coverage but requires an API specification (not always available) and generates synthetic requests that may not match real usage patterns.
- **Generation-based fuzzing**: Would work without recorded traffic but produces highly invalid requests and is difficult to tune for web APIs specifically.
- **Coverage-guided fuzzing (libFuzzer-style)**: Requires instrumented target binaries, which is not feasible for black-box web API testing.
- **Hybrid mutation + generation**: Would add complexity without clear benefit for the initial scope. Could be revisited if mutation-only results prove insufficient.

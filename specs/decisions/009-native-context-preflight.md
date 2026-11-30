# ADR-009: Count the final native model request before inference admission

## Status

Accepted. Exact context preflight is an explicit local profile capability;
existing profiles retain estimated counting by default.

## Context

The same FFUUZZ native request fits GPT-OSS's configured 8192-token window but
Qwen3.5's rendered initial prompt contains 8551–8615 input tokens. The generic
counter admitted that request, while llama.cpp rejected it before generation.
Byte estimates do not establish a model-template/tokenizer-specific context fit.

## Decision

`context_preflight` accepts `estimate` (default) or `llama_cpp`. It applies to
native AgentCaller connections. Text workflows use local estimates of messages,
sent response schemas and full output against the same 90% allowance; they do
not invoke the exact-count API.
Constructors validate configuration without network I/O or model discovery.

In exact mode the transport finishes the actual SDK JSON, including native tool
choice, schemas and private continuation. It sends those same bytes to the
reviewed llama.cpp `/v1/chat/completions/input_tokens` endpoint. There is no
synthetic completion, rendered-prompt persistence, request rewriting, count cache
or fallback to estimates. The first supported implementation is b11669 at
commit `620d2225cc436ab0b001e3200e590e3b286ef9ab`.

Metadata checks bind counting to the configured same-origin, single loaded text
model and per-slot context. Model identity/aliases, build, context and exposed
template identity are checked around counting and again after inference-queue
admission. A detectable change prevents dispatch. The endpoint has no atomic
count-and-generate lease or immutable weight identity: operators must retain
the observed loaded instance; these checks do not claim to defeat an external
reload which preserves every exposed identity field.

The measured input count plus the full requested output must fit the existing
90% context allowance. Only then does host admission reserve tokens and enter
the shared inference queue. Counting has its own bounded timeout. Queue waiting
uses the original task lifetime; the provider timeout starts after admission.
Cancellation and Stop still prevent generation. A reservation accepted before
a later local failure is settled as proven unsent; unknown dispatched outcomes
retain their conservative accounting.

The final retained JSON is dispatched once. Credentials, routing to the configured endpoint,
redirect rejection, byte limits, private-history ownership and safe error
categories remain enforced. Unsupported or malformed exact capability fails
closed; context overflow returns the existing context-limit category.

## Consequences

- Exact-mode admission reserves the measured input instead of a generic estimate.
- Exact mode adds bounded local metadata/count requests and requires a reviewed
  server API. LM Studio and other existing profiles keep `estimate` unless an
  operator deliberately selects the new capability.
- A larger loaded context may remove an observed fit failure. It does not prove
  model decision quality, successful tool use or later-turn context sufficiency.
- Global settings, named profiles and the saved connection editor expose the
  same closed mode. Changing saved settings requires the existing restart flow.

## Related

- [LLM provider contract](../infrastructure/llm-providers.md)
- [Autopilot roles](../contracts/autopilot-roles.md)
- [Reporting completion](008-host-verified-reporting-completion.md)

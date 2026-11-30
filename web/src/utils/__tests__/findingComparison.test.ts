import { describe, it, expect, vi } from "vitest";
import type { ArtifactPayload, Exchange } from "@/types/api";
import { findingFixture } from "@/test/finding-fixtures";
import { buildFindingComparison, comparisonBody } from "@/utils/findingComparison";
import { decodeBodyText } from "@/utils/body";

const exchange = (path: string, status = 200): Exchange => ({ request_id: path, started_at: "2026-10-16T10:00:00Z", duration_ms: 1, request: { method: "GET", path, body_b64: btoa('{"id":1}'), body_truncated: false }, response: { status, body_b64: btoa('{"ok":true}'), body_truncated: false } });
const artifact = (): ArtifactPayload => ({ schema_version: 2, finding_id: findingFixture.id, campaign_id: findingFixture.campaign_id, target: {}, failure_criterion: { type: "SERVER_ERROR" }, session: { schema_version: 1, id: "s", created_at: "2026-10-16T10:00:00Z", target: { scheme: "http", host: "local", port: 80, path: "/" }, entries: Array.from({ length: 15 }, (_, index) => exchange(`/candidate/${index}`, 500)) }, mutation_seed: "1", matched_exchange_index: 12 });
const encodeBytes = (bytes: Uint8Array) => btoa(String.fromCharCode(...bytes));
const encode = (text: string) => encodeBytes(new TextEncoder().encode(text));
const previewBytes = 49_152;

describe("Finding comparison provenance and body bounds", () => {
    it("uses the matched occurrence beyond the old eight-exchange preview and sequence control index", () => {
        const value = artifact(); value.server_error_control_session = { ...value.session, entries: [exchange("/wrong"), exchange("/original")] }; value.sequence_criterion = { control_index: 1 };
        const result = buildFindingComparison(findingFixture, value);
        expect(result.candidateRequest?.metadata.text).toContain("/candidate/12");
        expect(result.originalRequest?.metadata.text).toContain("/original");
        expect(result.originalRequest?.metadata.source).toBe("artifact.server_error_control_session.entries[1].request");
        expect(result.originalResponse?.metadata.source).toContain("server_error_control_session");
        expect(result.limitations.join(" ")).toContain("historical seed captures");
    });
    it("does not substitute another exchange or an external seed when mapping is missing", () => {
        const value = artifact(); value.matched_exchange_index = 100;
        const result = buildFindingComparison(findingFixture, value);
        expect(result.candidateRequest).toBeUndefined(); expect(result.originalRequest).toBeUndefined();
        expect(result.limitations.join(" ")).toContain("No other exchange was substituted");
    });
    it("rejects mismatched artifact identity", () => {
        const value = artifact(); value.finding_id = "another";
        expect(buildFindingComparison(findingFixture, value).candidateRequest).toBeUndefined();
    });
    it("withholds a stale attached response after minimization", () => {
        const value = artifact(); value.minimization = { info: { changed: true, kept_original_indices: [12] }, original_matched_exchange_index: 12, original_session: value.session };
        const result = buildFindingComparison(findingFixture, value);
        expect(result.candidateRequest).toBeDefined(); expect(result.candidateResponse).toBeUndefined();
        expect(result.limitations.join(" ")).toContain("not a response to the reduced request");
    });
    it("decodes Unicode and distinguishes omitted, binary, malformed and truncated captures", () => {
        const encoded = btoa(String.fromCharCode(...new TextEncoder().encode('{"name":"тест"}')));
        expect(comparisonBody({ body_b64: encoded, body_truncated: false }, "source").text).toContain("тест");
        expect(comparisonBody({ body_truncated: false }, "source").state).toBe("empty_or_not_captured");
        expect(comparisonBody({ body_b64: btoa("\u0000\u0001"), body_truncated: false }, "source").state).toBe("binary");
        expect(comparisonBody({ body_b64: "%%%", body_truncated: false }, "source").state).toBe("invalid_or_binary_encoding");
        expect(comparisonBody({ body_b64: btoa("x".repeat(100000)), body_truncated: false }, "source")).toMatchObject({ state: "truncated", truncated: true });
    });
    // A preview may omit one verified boundary character, never replace or repair invalid bytes.
    it.each([["é", 1], ["€", 1], ["€", 2], ["🌍", 1], ["🌍", 2], ["🌍", 3]] as const)("retains a valid prefix when %s is split after %i bytes", (character, captured) => {
        const prefix = "x".repeat(previewBytes - captured), encoded = encode(prefix + character + "suffix");
        expect(decodeBodyText(encoded).state).toBe("text");
        expect(comparisonBody({ body_b64: encoded, body_truncated: false }, "source")).toEqual({ state: "truncated", truncated: true, source: "source", text: prefix });
    });
    it.each(["é", "€", "🌍"])("keeps a complete %s at the preview boundary", character => {
        const prefix = "x".repeat(previewBytes - new TextEncoder().encode(character).length) + character;
        expect(comparisonBody({ body_b64: encode(prefix + "suffix"), body_truncated: false }, "source").text).toBe(prefix);
    });
    it.each([false, true])("rejects a genuinely incomplete captured tail with truncated=%s", body_truncated => {
        expect(comparisonBody({ body_b64: btoa("a\xe2"), body_truncated }, "source")).toMatchObject({ state: "invalid_or_binary_encoding", truncated: body_truncated });
    });
    it.each([{ sequence: [0xe2, 0x28, 0xa1] }, { sequence: [0xe0, 0x80, 0xaf] }, { sequence: [0xed, 0xa0, 0x80] }, { sequence: [0xf4, 0x90, 0x80, 0x80] }, { sequence: [0xf0, 0x9f] }])("rejects a malformed or incomplete boundary sequence $sequence", ({ sequence }) => {
        const bytes = new Uint8Array(previewBytes - 1 + sequence.length);
        bytes.fill(0x61); bytes.set(sequence, previewBytes - 1);
        expect(comparisonBody({ body_b64: encodeBytes(bytes), body_truncated: false }, "source")).toMatchObject({ state: "invalid_or_binary_encoding", truncated: true });
    });
    it.each([[0xff, "invalid_or_binary_encoding"], [0, "binary"]] as const)("does not hide byte %i inside a clipped body", (byte, state) => {
        const bytes = new Uint8Array(60_000).fill(0x61); bytes[100] = byte;
        expect(comparisonBody({ body_b64: encodeBytes(bytes), body_truncated: false }, "source")).toMatchObject({ state, truncated: true });
    });
    it("preserves a captured BOM while omitting a split final character", () => {
        const prefix = "\ufeff" + "x".repeat(previewBytes - 4);
        expect(comparisonBody({ body_b64: encode(prefix + "🌍suffix"), body_truncated: false }, "source").text).toBe(prefix);
    });
    it("decodes a bounded prefix rather than the complete large body", () => {
        const atob = vi.spyOn(globalThis, "atob");
        try {
            const result = comparisonBody({ body_b64: "eHh4".repeat(1_000_000), body_truncated: false }, "source");
            expect(result).toMatchObject({ state: "truncated", truncated: true, text: "x".repeat(previewBytes) });
            expect(atob).toHaveBeenCalledOnce();
            expect(atob.mock.calls[0]![0]).toHaveLength(65_536);
        } finally { atob.mockRestore(); }
    });

    // Empty queries carry a distinct request target even when their parameter string is empty.
    it("distinguishes /probe from /probe? in candidate and control metadata", () => {
        const value = artifact();
        const candidate = exchange("/probe", 500), control = exchange("/probe");
        candidate.request.force_query = true; candidate.request.query = "";
        control.request.force_query = false; control.request.query = "";
        value.session!.entries = [candidate]; value.matched_exchange_index = 0;
        value.server_error_control_session = { ...value.session!, entries: [control] };
        const result = buildFindingComparison(findingFixture, value);
        expect(result.candidateRequest?.metadata.text).toBe("GET /probe?\n");
        expect(result.originalRequest?.metadata.text).toBe("GET /probe\n");
    });
    it.each([false, true])("retains a nonempty raw query with force_query=%s", force_query => {
        const value = artifact(), candidate = exchange("/probe", 500);
        candidate.request.query = "a=1%3F&b="; candidate.request.force_query = force_query;
        value.session!.entries = [candidate]; value.matched_exchange_index = 0;
        expect(buildFindingComparison(findingFixture, value).candidateRequest?.metadata.text).toBe("GET /probe?a=1%3F&b=\n");
    });
});

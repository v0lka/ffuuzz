import { afterEach, describe, expect, it, vi } from "vitest";
import { getFindingArtifact } from "@/api/findings";
import type { ArtifactPayload } from "@/types/api";
import { findingFixture } from "@/test/finding-fixtures";
import { setAPIToken } from "@/api/access";

const artifact: ArtifactPayload = {
    schema_version: 2, finding_id: findingFixture.id, campaign_id: findingFixture.campaign_id,
    target: {}, failure_criterion: { type: "SERVER_ERROR" }, mutation_seed: "9007199254740993",
    session: { schema_version: 1, id: "seed-recording", created_at: findingFixture.created_at, target: { scheme: "https", host: "example.test", port: 443, path: "/" } },
};
const legacyJSON = (seed: string, schema_version?: number) => `${JSON.stringify({ ...artifact, schema_version, mutation_seed: undefined }).slice(0, -1)},"mutation_seed":${seed}}`;
afterEach(() => { setAPIToken(""); vi.unstubAllGlobals(); });

describe("Finding artifact wire format", () => {
    // Decode real JSON bytes so a number conversion would expose precision loss.
    it.each(["9007199254740993", "9223372036854775807", "-9223372036854775808"])("keeps the decimal int64 seed %s as an exact string", async mutation_seed => {
        const payload = { ...artifact, mutation_seed }, fetcher = vi.fn().mockResolvedValue(new Response(JSON.stringify(payload), { status: 200, headers: { "Content-Type": "application/json" } }));
        vi.stubGlobal("fetch", fetcher);
        const result = await getFindingArtifact(findingFixture.id);
        expect(result!.schema_version).toBe(2); expect(typeof result!.mutation_seed).toBe("string"); expect(result!.mutation_seed).toBe(mutation_seed);
        expect(JSON.parse(JSON.stringify(result)).mutation_seed).toBe(mutation_seed);
        expect(fetcher).toHaveBeenCalledWith("/api/v1/findings/finding-1/artifact", expect.objectContaining({ method: "GET" }));
    });
    it.each([undefined, 0, 1])("reads legacy artifacts with schema version %s without rewriting their safe numeric seed", async schema_version => {
        const payload = { ...artifact, schema_version, mutation_seed: 42 };
        vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify(payload), { status: 200 })));
        const result = await getFindingArtifact(findingFixture.id);
        expect(result).toEqual(payload); expect(result!.mutation_seed).toBe(42);
    });
    it.each([undefined, 0, 1].flatMap(version => ["9007199254740993", "9223372036854775807", "-9223372036854775808", "-9007199254740993"].map(seed => ({ version, seed }))))("preserves legacy int64 $seed with schema version $version", async ({ version, seed }) => {
        vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(legacyJSON(seed, version), { status: 200 })));
        const result = await getFindingArtifact(findingFixture.id);
        expect(result!.mutation_seed).toBe(seed); expect(result!.schema_version).toBe(version);
        expect(JSON.parse(JSON.stringify(result)).mutation_seed).toBe(seed);
    });
    it.each(["9007199254740991", "-9007199254740991", "0", "-0"])("keeps the safe legacy token %s numeric", async seed => {
        vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(legacyJSON(seed), { status: 200 })));
        expect((await getFindingArtifact(findingFixture.id))!.mutation_seed).toBe(JSON.parse(seed));
    });
    it("distinguishes escaped root keys from nested keys and quoted HTTP bodies", async () => {
        const body = String.raw`{"mutation_seed":9223372036854775807,"text":"quote\" backslash\\ and braces } ]"}`;
        const metadata = { note: "mutation_seed", nested: { mutation_seed: 42, list: [{ mutation_seed: 43 }] }, body, after: [{ response: { mutation_seed: 44 } }] };
        const source = String.raw`${JSON.stringify(metadata).slice(0, -1)}, "mutation\u005fseed": -9223372036854775808, "last":{"mutation_seed":45}}`;
        vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(source, { status: 200 })));
        const result = await getFindingArtifact(findingFixture.id);
        expect(result!.mutation_seed).toBe("-9223372036854775808"); expect(result).toMatchObject(metadata);
    });
    it.each([
        ['"mutation_seed":9223372036854775807,"mutation_seed":42', 42],
        ['"mutation_seed":42,"mutation\\u005fseed":9007199254740993', "9007199254740993"],
        ['"mutation_seed":9223372036854775807,"mutation_seed":"local-string"', "local-string"],
    ])("uses the final root property in %s", async (members, expected) => {
        vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(`{${members}}`, { status: 200 })));
        expect((await getFindingArtifact(findingFixture.id))!.mutation_seed).toBe(expected);
    });
    it("does not invent a root seed from nested fields or a quoted key", async () => {
        const source = String.raw`{"nested":{"mutation_seed":42},"list":[{"mutation_seed":43}],"body":"\"mutation_seed\":9007199254740993"}`;
        vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(source, { status: 200 })));
        const result = await getFindingArtifact(findingFixture.id);
        expect(result).not.toHaveProperty("mutation_seed"); expect(result).toEqual(JSON.parse(source));
    });
    it("preserves authorization and API read errors without parsing error bodies as artifacts", async () => {
        setAPIToken("artifact-read-token");
        const fetcher = vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: "ARTIFACT_UNAVAILABLE", message: "Not published", request_id: "artifact-read-422" }), { status: 422 }));
        vi.stubGlobal("fetch", fetcher);
        await expect(getFindingArtifact(findingFixture.id)).rejects.toMatchObject({ status: 422, code: "ARTIFACT_UNAVAILABLE", requestId: "artifact-read-422" });
        expect(new Headers(fetcher.mock.calls[0]![1].headers).get("Authorization")).toBe("Bearer artifact-read-token");
    });
    it("still rejects malformed JSON rather than repairing its extracted token", async () => {
        vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response('{"mutation_seed":9007199254740993,"broken":}', { status: 200 })));
        await expect(getFindingArtifact(findingFixture.id)).rejects.toBeInstanceOf(SyntaxError);
    });
});

import { beforeEach, afterEach, describe, it, expect, expectTypeOf, vi } from "vitest";
import { getFindingAnalysisInput } from "@/api/assessment";
import { attemptFixture } from "@/test/assessment-fixtures";
import { setAPIToken } from "@/api/access";
import { readDataset, readFeatures, readReview } from "@/api/assessmentSchemas";
import { datasetFixture, featuresFixture, reviewFixture } from "@/test/assessment-fixtures";
import type { DatasetExample, FindingAnalysisAttempt, FindingFeatures, FindingReview, ReviewInput } from "@/types/assessment";

const fetcher = vi.fn();
const respond = (text: string, status = 200) => ({ status, ok: status < 400, text: async () => text, json: async () => JSON.parse(text) });
const envelope = (input: string, changes: Record<string, unknown> = {}) => `${JSON.stringify({ ...attemptFixture, ...changes }).slice(0, -1)},"input":${input}}`;

beforeEach(() => { fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => { setAPIToken(""); vi.unstubAllGlobals(); });

describe("assessment UI projections of generated fields", () => {
    it("keeps review labels, priorities and required revisions stricter than the wire types", () => {
        expectTypeOf<FindingReview["label"]>().toEqualTypeOf<"true_positive" | "false_positive" | "unknown">();
        expectTypeOf<FindingReview["priority"]>().toEqualTypeOf<0 | 1 | 2 | 3 | undefined>();
        expectTypeOf<ReviewInput["expected_revision"]>().toEqualTypeOf<number>();
        expectTypeOf<DatasetExample["label"]>().toEqualTypeOf<"true_positive" | "false_positive">();
        expectTypeOf<DatasetExample["split"]>().toEqualTypeOf<"train" | "validation" | "test">();
    });
    it("keeps nullable missing-feature lists and excludes private analysis input from receipt types", () => {
        expectTypeOf<FindingFeatures["missing"]>().toEqualTypeOf<string[] | null>();
        expectTypeOf<DatasetExample["missing"]>().toEqualTypeOf<string[] | null>();
        expectTypeOf<Extract<keyof FindingAnalysisAttempt, "input" | "batch_job_id" | "batch_ordinal">>().toEqualTypeOf<never>();
        expectTypeOf<FindingAnalysisAttempt["status"]>().toEqualTypeOf<"running" | "succeeded" | "failed" | "interrupted">();
    });
    it("continues decoding nullable missing-feature lists in features, reviews and datasets", () => {
        const features = { ...featuresFixture, missing: null };
        expect(readFeatures(features)).toEqual(features);
        expect(readReview({ ...reviewFixture, features })).toMatchObject({ features: { missing: null } });
        expect(readDataset({ ...datasetFixture, missing: null })).toMatchObject({ missing: null });
    });
    it("retains non-null feature maps and the existing priority/label checks", () => {
        expect(() => readFeatures({ ...featuresFixture, values: null })).toThrow();
        expect(() => readDataset({ ...datasetFixture, features: null })).toThrow();
        expect(() => readReview({ ...reviewFixture, priority: 4 })).toThrow();
        expect(() => readDataset({ ...datasetFixture, label: "unknown" })).toThrow();
    });
});

describe("Saved analysis input transport", () => {
    it("preserves exact input bytes including escapes, whitespace, key order and large integers", async () => {
        const input = String.raw`{ "schema_version":2, "finding_id":"finding-1", "diagnostics":["\u003cscript\u003e","quote\" and braces } ["], "z":9007199254740993, "10":10, "2":2 }`;
        fetcher.mockResolvedValueOnce(respond(envelope(input)));
        const result = await getFindingAnalysisInput("finding-1", attemptFixture);
        expect(result.json).toBe(input); expect(result.input.finding_id).toBe("finding-1"); expect(result.json).toContain("9007199254740993");
        expect(JSON.stringify(result.input)).not.toBe(input);
    });
    it("selects the top-level input instead of matching nested keys or quoted text", async () => {
        const input = '{"finding_id":"finding-1","schema_version":2,"nested":{"input":{"message":"} \\\" input"}},"list":[{},[]]}';
        const prefix = JSON.stringify({ ...attemptFixture, metadata: { input: { wrong: true } }, note: '"input": {}' });
        fetcher.mockResolvedValueOnce(respond(`${prefix.slice(0, -1)}, "inpu\u0074" : ${input} }`));
        expect((await getFindingAnalysisInput("finding-1", attemptFixture)).json).toBe(input);
    });
    it("uses the shared authorization header and encoded identities", async () => {
        setAPIToken("saved-input-test-token");
        const findingId = "finding/with?characters", attempt = { ...attemptFixture, id: "attempt/with?characters", finding_id: findingId };
        fetcher.mockResolvedValueOnce(respond(`${JSON.stringify(attempt).slice(0, -1)},"input":${JSON.stringify({ schema_version: 2, finding_id: findingId })}}`));
        await getFindingAnalysisInput(findingId, attempt);
        expect(fetcher).toHaveBeenCalledWith("/api/v1/findings/finding%2Fwith%3Fcharacters/analyses/attempt%2Fwith%3Fcharacters", expect.objectContaining({ method: "GET" }));
        expect(new Headers(fetcher.mock.calls[0]![1].headers).get("Authorization")).toBe("Bearer saved-input-test-token");
    });
    it("preserves API error codes and request IDs for unavailable or foreign attempts", async () => {
        fetcher.mockResolvedValueOnce(respond(JSON.stringify({ error: "NOT_FOUND", message: "Analysis not found", request_id: "saved-input-404" }), 404));
        await expect(getFindingAnalysisInput("finding-1", attemptFixture)).rejects.toMatchObject({ status: 404, code: "NOT_FOUND", requestId: "saved-input-404" });
    });
    it.each([
        ["missing snapshot", undefined, {}],
        ["array instead of evidence", "[]", {}],
        ["foreign attempt", '{"schema_version":2,"finding_id":"finding-1"}', { id: "another-attempt" }],
        ["changed digest", '{"schema_version":2,"finding_id":"finding-1"}', { input_sha256: "b".repeat(64) }],
        ["foreign input", '{"schema_version":2,"finding_id":"another-finding"}', {}],
        ["different evidence schema", '{"schema_version":1,"finding_id":"finding-1"}', {}],
    ])("rejects %s instead of exporting an unrelated snapshot", async (_name, input, changes) => {
        fetcher.mockResolvedValueOnce(respond(input ? envelope(input, changes) : JSON.stringify(attemptFixture)));
        await expect(getFindingAnalysisInput("finding-1", attemptFixture)).rejects.toThrow();
    });
    it("rejects snapshots over the supported evidence byte limit", async () => {
        fetcher.mockResolvedValueOnce(respond(envelope(JSON.stringify({ schema_version: 2, finding_id: "finding-1", text: "я".repeat(70 * 1024) }))));
        await expect(getFindingAnalysisInput("finding-1", attemptFixture)).rejects.toThrow("128 KiB");
    });
});

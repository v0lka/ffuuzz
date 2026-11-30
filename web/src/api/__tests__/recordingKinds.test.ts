import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setRecordingKind, getRecording, importRecordings } from "../recordings";
import { ApiClientError } from "../client";
import { recordingFixture } from "@/test/api-fixtures";
import type { AssignableRecordingKind } from "@/types/api";

const fetcher = vi.fn();
const id = "55555555-5555-4555-8555-555555555555";
const metadata = { ...recordingFixture, id, entries: undefined, source: "legacy" };
const reply = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
beforeEach(() => { fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => vi.unstubAllGlobals());

describe("recording purpose boundary", () => {
    it.each(["independent", "scenario"] as const)("explicitly patches %s and preserves the declared source", async kind => {
        fetcher.mockResolvedValueOnce(reply({ ...metadata, kind }));
        await expect(setRecordingKind(id, kind)).resolves.toEqual({ ...metadata, kind });
        expect(fetcher).toHaveBeenCalledOnce();
        expect(fetcher.mock.calls[0]![0]).toBe(`/api/v1/recordings/${id}/kind`);
        expect(fetcher.mock.calls[0]![1]).toMatchObject({ method: "PATCH", body: JSON.stringify({ kind }) });
        expect(fetcher.mock.calls[0]![1].headers["content-type"]).toBe("application/json");
        expect(fetcher.mock.calls[0]![1].signal).toBeUndefined();
    });
    it.each([
        null, [], {}, { ...metadata, kind: "unclassified" }, { ...metadata, kind: "scenario" },
        { ...metadata, kind: "independent", id: "another" }, { ...metadata, kind: "independent", source: "guessed" },
    ])("rejects malformed or mismatched classification receipts without resubmission (%j)", async value => {
        fetcher.mockResolvedValueOnce(reply(value));
        await expect(setRecordingKind(id, "independent")).rejects.toThrow(); expect(fetcher).toHaveBeenCalledOnce();
    });
    it("rejects empty or malformed JSON acknowledgements", async () => {
        fetcher.mockResolvedValueOnce(new Response(null, { status: 204 })).mockResolvedValueOnce(new Response('{"kind":'));
        await expect(setRecordingKind(id, "scenario")).rejects.toThrow();
        await expect(setRecordingKind(id, "scenario")).rejects.toBeInstanceOf(SyntaxError);
        expect(fetcher).toHaveBeenCalledTimes(2);
    });
    it.each([400, 404])("keeps a %s rejection as an error and never repeats PATCH", async status => {
        fetcher.mockResolvedValueOnce(reply({ error: status === 404 ? "NOT_FOUND" : "INVALID_RECORDING_KIND", message: "Choose a purpose", request_id: "kind-request" }, status));
        await expect(setRecordingKind(id, "scenario")).rejects.toMatchObject({ status, requestId: "kind-request" });
        expect(fetcher).toHaveBeenCalledOnce();
    });
    it("does not send an invalid choice even from an untyped caller", async () => {
        await expect(setRecordingKind(id, "unclassified" as AssignableRecordingKind)).rejects.toThrow("Choose");
        expect(fetcher).not.toHaveBeenCalled();
    });
    it.each(["legacy", "proxy", "har", "openapi", "crawl", "json"])("accepts the explicit %s source without inferring purpose", async source => {
        fetcher.mockResolvedValueOnce(reply({ ...metadata, source, kind: "unclassified", entry_count: 1 }));
        await expect(getRecording(id)).resolves.toMatchObject({ kind: "unclassified", source });
    });
    it("requires purpose and provenance on current server output", async () => {
        fetcher.mockResolvedValueOnce(reply({ ...metadata, kind: undefined })).mockResolvedValueOnce(reply({ ...metadata, source: undefined }));
        await expect(getRecording(id)).rejects.toThrow("invalid recording");
        await expect(getRecording(id)).rejects.toThrow("invalid recording");
    });
    it("leaves omitted kind and explicit choices unchanged in JSON import input", async () => {
        const legacyInput = { ...recordingFixture, kind: undefined, source: undefined };
        const explicitInput = { ...recordingFixture, id: "explicit", kind: "independent" as const };
        fetcher.mockResolvedValueOnce(reply({ imported: 2, skipped: 0, failed: 0, total: 2, session_ids: [legacyInput.id, explicitInput.id], skipped_session_ids: null }, 201));
        await importRecordings([legacyInput, explicitInput]);
        const body = JSON.parse(fetcher.mock.calls[0]![1].body);
        expect(body.sessions[0]).not.toHaveProperty("kind"); expect(body.sessions[0]).not.toHaveProperty("source");
        expect(body.sessions[1].kind).toBe("independent");
    });
    it("retains typed API errors", async () => {
        fetcher.mockResolvedValueOnce(reply({ error: "NOT_FOUND", message: "Missing recording", request_id: "missing" }, 404));
        await expect(setRecordingKind(id, "scenario")).rejects.toBeInstanceOf(ApiClientError);
    });
});

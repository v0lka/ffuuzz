import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { getGRPCObject, getGRPCOperation, listGRPC } from "../grpc";
import { grpcCampaign, grpcIDs, grpcOperation, grpcRun, grpcRunCampaign } from "@/test/grpc-fixtures";
import { runCompletionReasonValues } from "@/types/control-api.generated";

const fetcher = vi.fn();
const reply = (value: unknown) => new Response(JSON.stringify(value));
beforeEach(() => { fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => vi.unstubAllGlobals());

// Real transport boundaries reject malformed saved inputs before caching any campaign receipt.
describe("native gRPC run history responses", () => {
    it.each(["9007199254740993", "9223372036854775807", "-9223372036854775808", "0"])("preserves seed %s exactly with every saved parameter", async seed => {
        const value = { ...grpcRunCampaign, run: { ...grpcRun, seed } };
        fetcher.mockResolvedValueOnce(reply(value));
        const campaign = await getGRPCObject("campaign", grpcIDs.campaign);
        expect(campaign).toEqual(value); expect(campaign.run?.seed).toBe(seed);
    });
    it("accepts an old campaign without fabricating run parameters, times or a completion reason", async () => {
        fetcher.mockResolvedValueOnce(reply(grpcCampaign));
        const campaign = await getGRPCObject("campaign", grpcIDs.campaign);
        expect(campaign).toEqual(grpcCampaign);
        for (const field of ["run", "started_at", "finished_at", "completion_reason"]) expect(campaign).not.toHaveProperty(field);
    });
    it.each(runCompletionReasonValues)("accepts the public completion reason %s", async completion_reason => {
        fetcher.mockResolvedValueOnce(reply({ ...grpcRunCampaign, completion_reason }));
        expect((await getGRPCObject("campaign", grpcIDs.campaign)).completion_reason).toBe(completion_reason);
    });
    it.each([
        { run: null }, { run: {} }, { run: { ...grpcRun, seed: 9007199254740992 } },
        { run: { ...grpcRun, seed: "9e15" } }, { run: { ...grpcRun, seed: "9223372036854775808" } }, { run: { ...grpcRun, seed: "-9223372036854775809" } },
        { run: { ...grpcRun, id: grpcIDs.finding } }, { run: { ...grpcRun, config_version: 0 } },
        { run: { ...grpcRun, operators: [1] } }, { run: { ...grpcRun, recording_id: "not-a-uuid" } },
        { run: { ...grpcRun, schema_digest: null } }, { run: { ...grpcRun, max_tests: -1 } },
        { run: { ...grpcRun, request_bytes: "24" } }, { run: { ...grpcRun, request_messages: 1.5 } }, { run: { ...grpcRun, stream: "true" } },
        { run: { ...grpcRun, rps: Number.MAX_SAFE_INTEGER + 1 } }, { run: { ...grpcRun, duration_sec: -1 } },
        { started_at: "yesterday" }, { finished_at: false }, { completion_reason: "PRIVATE_ERROR" },
    ])("rejects invalid lifecycle or manifest fields %#", async patch => {
        fetcher.mockResolvedValueOnce(reply({ ...grpcRunCampaign, ...patch }));
        await expect(getGRPCObject("campaign", grpcIDs.campaign)).rejects.toThrow("invalid gRPC campaign");
        expect(fetcher).toHaveBeenCalledOnce();
    });
    it("checks the same manifest in paginated history and completed operation results", async () => {
        const campaign = { ...grpcRunCampaign, run: { ...grpcRun, seed: "rounded" } };
        fetcher.mockResolvedValueOnce(reply({ items: [campaign], limit: 20, offset: 0, redacted: true }));
        await expect(listGRPC("campaign", { limit: 20, offset: 0 })).rejects.toThrow("invalid gRPC campaign page");
        fetcher.mockResolvedValueOnce(reply({ ...grpcOperation, kind: "start_grpc_campaign", status: "COMPLETED", result: campaign }));
        await expect(getGRPCOperation(grpcIDs.operation)).rejects.toThrow("invalid gRPC operation");
    });
    it("accepts nil operators and preserves explicit zero measurements without defaults", async () => {
        const run = { ...grpcRun, operators: null, request_messages: 0, request_bytes: 0, stream: false };
        fetcher.mockResolvedValueOnce(reply({ ...grpcRunCampaign, run }));
        expect((await getGRPCObject("campaign", grpcIDs.campaign)).run).toEqual(run);
    });
});

import { afterEach, describe, expect, it, vi } from "vitest";
import { getGRPCDetail, getGRPCObject, getGRPCOperation, listGRPC, submitGRPCAction } from "../grpc";
import { grpcCampaign, grpcDetail, grpcFinding, grpcIDs, grpcOperation, grpcRecording, grpcStats, grpcStopControl, grpcStopOperation } from "@/test/grpc-fixtures";

const respond = (value: unknown) => vi.stubGlobal("fetch", vi.fn().mockImplementation(async () => new Response(JSON.stringify(value), { status: 200 })));
afterEach(() => vi.unstubAllGlobals());

// Exercise the actual RunControls result shape through the ordinary REST decoders.
describe("gRPC durable stop receipts", () => {
    it("accepts a completed intent through both submission and operation lookup", async () => {
        respond(grpcStopOperation);
        expect(await submitGRPCAction(`/grpc/campaigns/${grpcIDs.campaign}/stop`, { request_key: "stop-key" })).toEqual(grpcStopOperation);
        expect(await getGRPCOperation(grpcIDs.operation)).toEqual(grpcStopOperation);
    });
    it.each([[true, false], [false, true]])("preserves requested=%s and closed=%s without deriving campaign status", async (requested, closed) => {
        const value = { ...grpcStopOperation, result: { ...grpcStopControl, requested, closed } };
        respond(value); expect(await getGRPCOperation(grpcIDs.operation)).toEqual(value);
    });
    it.each([
        { kind: "http" }, { requested: "true" }, { closed: 0 }, { run_id: "invalid" }, { id: grpcIDs.finding },
        { resource_id: grpcIDs.recording }, { run_id: grpcIDs.recording }, { created_at: "yesterday" },
    ])("rejects malformed or mismatched run controls %#", async patch => {
        respond({ ...grpcStopOperation, result: { ...grpcStopControl, ...patch } });
        await expect(getGRPCOperation(grpcIDs.operation)).rejects.toThrow("invalid gRPC operation");
    });
    it.each([{ kind: "start_grpc_campaign" }, { status: "RUNNING" }, { run_id: undefined }, { resource_id: undefined }])("rejects an unrelated or incomplete outer stop receipt %#", async patch => {
        respond({ ...grpcStopOperation, ...patch }); await expect(getGRPCOperation(grpcIDs.operation)).rejects.toThrow("invalid gRPC operation");
    });
});

// Only passive recording data may lack a schema; active protocol paths remain strict.
describe("schema-less native gRPC capture", () => {
    it("accepts capture metadata in a card and history page", async () => {
        const value = { ...grpcRecording, schema_id: "", streaming_shape_known: false };
        respond(value); expect(await getGRPCObject("recording", grpcIDs.recording)).toEqual(value);
        const page = { items: [value], limit: 20, offset: 0, redacted: true };
        respond(page); expect(await listGRPC("recording", { limit: 20, offset: 0 })).toEqual(page);
    });
    it("accepts capture detail with unavailable protobuf decoding", async () => {
        const value = { ...grpcDetail, exchange: { ...grpcDetail.exchange, schema_id: "", requests: [{ index: 0, bytes: 12, truncated: false, unavailable: "schema_unavailable" }] } };
        respond(value); expect(await getGRPCDetail("recording", grpcIDs.recording, false, new AbortController().signal)).toEqual(value);
    });
    it("rejects a claimed known shape without a schema", async () => {
        respond({ ...grpcRecording, schema_id: "", streaming_shape_known: true });
        await expect(getGRPCObject("recording", grpcIDs.recording)).rejects.toThrow("invalid gRPC recording");
    });
    it("keeps campaign, finding and replay schema requirements", async () => {
        respond({ ...grpcCampaign, schema_id: "" }); await expect(getGRPCObject("campaign", grpcIDs.campaign)).rejects.toThrow();
        respond({ ...grpcFinding, schema_id: "" }); await expect(getGRPCObject("finding", grpcIDs.finding)).rejects.toThrow();
        respond({ ...grpcDetail, id: grpcIDs.finding, kind: "finding", exchange: { ...grpcDetail.exchange, schema_id: "" } });
        await expect(getGRPCDetail("finding", grpcIDs.finding, false, new AbortController().signal)).rejects.toThrow();
        respond({ ...grpcOperation, status: "COMPLETED", result: { schema_id: "", method: "/test.Echo/Call", status_code: 0, status_name: "OK", duration_ms: 1, queue_wait_ms: 0, request_bytes: 0, response_bytes: 0, request_messages: 1, response_messages: 1, response_decode_error: false, response_limit: false, client_streaming: false, server_streaming: false, stats: grpcStats, redacted: true } });
        await expect(getGRPCOperation(grpcIDs.operation)).rejects.toThrow("invalid gRPC operation");
    });
});

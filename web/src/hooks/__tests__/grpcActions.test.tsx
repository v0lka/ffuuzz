import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, renderHook, waitFor } from "@testing-library/react";
import { QueryClientProvider, type QueryClient } from "@tanstack/react-query";
import { useGRPCAction } from "@/hooks/grpc";
import { createTestQueryClient } from "@/test/test-utils";
import { grpcCampaign, grpcIDs, grpcOperation, grpcStopOperation } from "@/test/grpc-fixtures";

const fetcher = vi.fn();
const reply = (value: unknown, status = 202) => new Response(JSON.stringify(value), { status });
const stopPath = `/grpc/campaigns/${grpcIDs.campaign}/stop`;
const posts = () => fetcher.mock.calls.filter(([, init]) => init?.method === "POST");
let client: QueryClient;
function setup(mode: "keyed" | "stop" = "keyed") {
    client = createTestQueryClient();
    const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    return renderHook(() => useGRPCAction(mode), { wrapper });
}
beforeEach(() => {
    fetcher.mockReset().mockImplementation(async () => reply(grpcOperation));
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => { client?.clear(); vi.unstubAllGlobals(); });

// Exercise real request serialization and receipt decoding without target traffic.
describe("gRPC action retry identities", () => {
    it.each([
        ["Start", "/grpc/campaigns", { config: { max_tests: 3 } }],
        ["Reproduce", `/grpc/findings/${grpcIDs.finding}/reproduce`, { tls: {} }],
        ["Replay", "/grpc/replay", { request: { request_json: "{}" } }],
        ["Saved replay", `/grpc/recordings/${grpcIDs.recording}/replay`, { tls: {} }],
        ["Discover", "/grpc/discover", { request: { target_url: "https://rpc.test" } }],
    ])("keeps %s keyed and reuses its exact body after an uncertain response", async (_label, path, args) => {
        fetcher.mockRejectedValueOnce(new TypeError("Connection dropped after acceptance"));
        const view = setup();
        await act(async () => { expect(await view.result.current.run(path, args)).toBe(false); });
        await act(async () => { expect(await view.result.current.run(path, args)).toBe(true); });
        expect(posts()).toHaveLength(2);
        const first = JSON.parse(String(posts()[0]![1].body));
        expect(first.request_key).toEqual(expect.any(String)); expect(first.request_key.length).toBeGreaterThan(0);
        expect(first).toMatchObject(args); expect(posts()[1]![1].body).toBe(posts()[0]![1].body);
        view.unmount();
    });

    it("freezes the Stop run across an uncertain response and blocks overlapping submissions", async () => {
        let reject!: (cause: Error) => void;
        fetcher.mockImplementationOnce(() => new Promise<Response>((_resolve, fail) => { reject = fail; }));
        fetcher.mockImplementation(async () => reply(grpcStopOperation));
        const view = setup("stop");
        let first!: Promise<boolean>;
        act(() => { first = view.result.current.run(stopPath, { request_key: "must-not-be-sent" }); });
        const laterPath = `/grpc/campaigns/${grpcIDs.recording}/stop`;
        await act(async () => { expect(await view.result.current.run(laterPath, {})).toBe(false); });
        expect(posts()).toHaveLength(1); await waitFor(() => expect(view.result.current.pending).toBe(true));
        await act(async () => { reject(new TypeError("Connection dropped after acceptance")); expect(await first).toBe(false); });
        await act(async () => { expect(await view.result.current.run(laterPath, {})).toBe(true); });
        expect(posts()).toHaveLength(2);
        for (const [path, init] of posts()) {
            expect(path).toBe(`/api/v1${stopPath}`);
            expect(JSON.parse(String(init.body))).toEqual({});
            expect(new Headers(init.headers).get("Content-Type")).toBe("application/json");
            expect(new Headers(init.headers).has("Idempotency-Key")).toBe(false);
        }
        await act(async () => { expect(await view.result.current.run(laterPath, {})).toBe(false); });
        expect(posts()).toHaveLength(2); view.unmount();
    });

    it.each([
        ["RunControl", grpcStopOperation],
        ["legacy campaign", { ...grpcStopOperation, run_id: undefined, result: grpcCampaign }],
    ])("retains the accepted %s receipt on a read error without resubmitting Stop", async (_label, receipt) => {
        let unavailable = true;
        fetcher.mockImplementation(async (_path: string, init?: RequestInit) => init?.method === "POST" || !unavailable
            ? reply(receipt)
            : reply({ error: "TEMPORARY_UNAVAILABLE", message: "Status read failed", request_id: "stop-operation-read" }, 503));
        const view = setup("stop");
        await act(async () => { expect(await view.result.current.run(stopPath, {})).toBe(true); });
        await waitFor(() => expect(view.result.current.operationError).toBeTruthy());
        expect(view.result.current.operation).toEqual(receipt);
        expect(view.result.current.operationError?.message).toContain("Status read failed");
        expect(view.result.current.locked).toBe(true);
        await act(async () => { expect(await view.result.current.run(stopPath, {})).toBe(false); });
        unavailable = false;
        await act(async () => { await view.result.current.refresh(); });
        await waitFor(() => expect(view.result.current.operationError).toBeNull()); expect(posts()).toHaveLength(1);
        view.unmount();
    });
});

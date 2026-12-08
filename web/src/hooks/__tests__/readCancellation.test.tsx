import { useCampaignRun, useCampaignRuns } from "@/hooks/campaignRuns";
import { useCaptureStatus } from "@/hooks/captureStatus";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, renderHook, waitFor } from "@testing-library/react";
import { QueryClientProvider } from "@tanstack/react-query";
import { createTestQueryClient } from "@/test/test-utils";
import { queryKeys, useCampaign, useCampaignChoices, useCampaignStats, useConfig, useDashboardSummary, useFinding, useFindingArtifact, useHealth, useRecording, useRecordings, useStartCampaign } from "@/hooks/queries";
import { useGRPCSchema } from "@/hooks/grpc";
import { useCampaignVisualization } from "@/hooks/visualization";
import { get, parseApiErrorResponse } from "@/api/client";
import { campaignFixture } from "@/test/api-fixtures";
import { campaignCommandFixture } from "@/test/campaign-command-fixtures";

// Browser sources have no Node type dependency; describe only this test server's API.
interface TestResponse { on(event: string, callback: () => void): void; writeHead(status: number, headers: Record<string, string>): void; write(body: string): void; end(body: string): void }
interface TestServer { once(event: string, callback: (error: Error) => void): void; listen(port: number, host: string, callback: () => void): void; address(): { port: number } | string | null; closeAllConnections(): void; close(callback: () => void): void }
interface TrackedRequest { path: string; method: string; closed: boolean; closedPromise: Promise<void> }
const { createServer } = await vi.importActual<{ createServer: (handler: (request: { url?: string; method?: string }, response: TestResponse) => void) => TestServer }>("node:http");

// Use a real HTTP socket: cancellation must reach the server and body reader.
const nativeFetch = globalThis.fetch;
let server: TestServer, origin: string;
let requests: TrackedRequest[] = [];
// One-shot arrival gate: a test installs a resolver before triggering a read, and the
// server resolves it exactly when that request lands — no polling window or timeout.
let requestArrived: (() => void) | undefined;
let postPhase: "accepted" | "headers" | "json" = "accepted", postHeaders = 0;
const network = vi.fn();
// A new origin per test keeps fetch's connection pool away from retired sockets.
beforeEach(async () => {
    requests = []; postPhase = "accepted"; postHeaders = 0; requestArrived = undefined;
    server = createServer((request, response) => {
        let closedResolve!: () => void;
        const row: TrackedRequest = { path: request.url!, method: request.method!, closed: false, closedPromise: new Promise<void>(resolve => { closedResolve = resolve; }) };
        requests.push(row);
        const arrived = requestArrived; requestArrived = undefined; arrived?.();
        response.on("close", () => { row.closed = true; closedResolve(); });
        if (request.method === "POST") {
            if (postPhase === "headers") return;
            response.writeHead(202, { "Content-Type": "application/json", Location: `/api/v1/operations/${campaignCommandFixture.id}` });
            if (postPhase === "json") { response.write('{"id":'); return; }
            response.end(JSON.stringify(campaignCommandFixture));
        } else if (request.url === "/slow-body") {
            response.writeHead(200, { "Content-Type": "application/json" });
            response.write('{"pending":');
        }
    });
    await new Promise<void>((resolve, reject) => { server.once("error", reject); server.listen(0, "127.0.0.1", resolve); });
    const address = server.address();
    if (!address || typeof address === "string") throw new Error("No test server address");
    origin = `http://127.0.0.1:${address.port}`;
    network.mockReset().mockImplementation((path: string, init?: RequestInit) =>
        nativeFetch(new URL(path, origin), init).then(response => {
            if (init?.method === "POST") postHeaders++;
            return response;
        }),
    );
    vi.stubGlobal("fetch", network);
});
afterEach(async () => {
    await new Promise<void>(resolve => {
        server.close(() => resolve());
        server.closeAllConnections();
    });
    vi.unstubAllGlobals();
});
function setup<T>(useRead: () => T) {
    const client = createTestQueryClient();
    client.setDefaultOptions({ queries: { retry: false, gcTime: Infinity } });
    const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    return { client, wrapper, ...renderHook(useRead, { wrapper }) };
}

describe("query reads abort their HTTP requests", () => {
    it.each([
        ["campaign detail", () => useCampaign("campaign-1")],
        ["campaign run history", () => useCampaignRuns("campaign-1", 0, "FINISHED")],
        ["campaign run detail", () => useCampaignRun("campaign-1", "run-1")],
        ["campaign statistics", () => useCampaignStats("campaign-1")],
        ["infinite campaign choices", () => useCampaignChoices()],
        ["recording detail", () => useRecording("recording-1", true)],
        ["recording list", () => useRecordings({ limit: 20 })],
        ["capture acknowledgements", () => useCaptureStatus()],
        ["finding detail", () => useFinding("finding-1")],
        ["raw artifact reader", () => useFindingArtifact("finding-1")],
        ["settings", () => useConfig()],
        ["health", () => useHealth()],
        ["dashboard", () => useDashboardSummary()],
        ["gRPC schema page", () => useGRPCSchema("schema-1")],
        ["visualization", () => useCampaignVisualization("campaign-1")],
    ] as const)("closes a pending %s socket when its last observer leaves", async (_name, useRead) => {
        const view = setup<unknown>(useRead);
        try {
            await waitFor(() => expect(requests).toHaveLength(1));
            expect(requests[0]!.closed).toBe(false);
            view.unmount();
            await waitFor(() => expect(requests[0]!.closed).toBe(true));
            expect(network.mock.calls[0]![1].signal.aborted).toBe(true);
            expect(requests.every(row => row.method === "GET")).toBe(true);
            expect(view.client.getQueryCache().getAll().every(query => query.state.fetchStatus === "idle" && !query.state.error && query.state.data === undefined)).toBe(true);
        } finally { view.unmount(); view.client.clear(); }
    });

    it("aborts the previous identity on navigation and keeps the new request alive", async () => {
        let id = "old";
        const view = setup(() => useCampaign(id));
        try {
            await waitFor(() => expect(requests).toHaveLength(1));
            id = "new"; view.rerender();
            await waitFor(() => { expect(requests).toHaveLength(2); expect(requests[0]!.closed).toBe(true); });
            expect(requests[1]!.path).toBe("/api/v1/campaigns/new"); expect(requests[1]!.closed).toBe(false);
            expect(view.client.getQueryData(queryKeys.campaigns.detail("old"))).toBeUndefined();
        } finally { view.unmount(); view.client.clear(); }
    });

    it("keeps a shared read alive until its last observer leaves", async () => {
        // Deterministic arrival gate: the server resolves this when the shared
        // request lands, replacing waitFor's polling timeout with the event itself.
        const sharedRequestArrived = new Promise<void>(resolve => { requestArrived = resolve; });
        const first = setup(() => useCampaign("shared"));
        const second = renderHook(() => useCampaign("shared"), { wrapper: first.wrapper });
        try {
            await sharedRequestArrived;
            expect(network).toHaveBeenCalledTimes(1);
            const signal = network.mock.calls[0]![1].signal;
            first.unmount();
            // The last-observer abort is synchronous within unmount: while the second
            // observer is still subscribed the shared signal must stay live.
            expect(signal.aborted).toBe(false);
            expect(requests[0]!.closed).toBe(false);
            second.unmount();
            expect(signal.aborted).toBe(true);
            // Await the server's own close event instead of racing a timeout.
            await requests[0]!.closedPromise;
            expect(network).toHaveBeenCalledTimes(1);
        } finally { first.unmount(); second.unmount(); first.client.clear(); }
    });

    it("does not send stop or cancel commands for accepted background work on unmount", async () => {
        const view = setup(() => ({ read: useCampaign(campaignFixture.id), start: useStartCampaign() }));
        try {
            await waitFor(() => expect(requests).toHaveLength(1));
            await act(async () => { await view.result.current.start.mutateAsync(campaignFixture.id); });
            view.unmount();
            await waitFor(() => expect(requests.filter(row => row.method === "GET").every(row => row.closed)).toBe(true));
            expect(requests.filter(row => row.method === "POST").map(row => row.path)).toEqual(["/api/v1/campaigns/campaign-1/start"]);
            const submissionSignal = network.mock.calls.find(([, init]) => init.method === "POST")![1].signal;
            expect(submissionSignal).toBeInstanceOf(AbortSignal); expect(submissionSignal.aborted).toBe(false);
        } finally { view.unmount(); view.client.clear(); }
    });

    // A real pending POST and body reader must release their sockets on navigation.
    it.each(["headers", "json"] as const)("closes pending command %s on unmount without sending Stop", async phase => {
        postPhase = phase;
        const view = setup(() => useStartCampaign("campaign-1"));
        let result!: Promise<unknown>;
        act(() => { result = view.result.current.mutateAsync("campaign-1").catch(error => error); });
        try {
            await waitFor(() => expect(requests).toHaveLength(1));
            if (phase === "json") await waitFor(() => expect(postHeaders).toBe(1));
            view.unmount();
            expect(await result).toBeInstanceOf(Error);
            await waitFor(() => expect(requests[0]!.closed).toBe(true));
            expect(requests.map(row => [row.method, row.path])).toEqual([["POST", "/api/v1/campaigns/campaign-1/start"]]);
            expect(sessionStorage.getItem("ffuuzz.campaign-command.v1:campaign-1:start")).toContain("ffuuzz-");
        } finally { view.unmount(); view.client.clear(); }
    });

    it("interrupts a response body after HTTP headers have already arrived", async () => {
        const controller = new AbortController();
        const result = get("/slow-body", undefined, controller.signal).catch(error => error);
        await waitFor(() => expect(requests).toHaveLength(1));
        controller.abort();
        expect(await result).toMatchObject({ name: "AbortError" });
        await waitFor(() => expect(requests[0]!.closed).toBe(true));
    });

    it("preserves AbortError while reading an HTTP error body", async () => {
        const controller = new AbortController();
        const response = await nativeFetch(`${origin}/slow-body`, { signal: controller.signal });
        const result = parseApiErrorResponse(response).catch(error => error);
        controller.abort();
        expect(await result).toMatchObject({ name: "AbortError" });
    });
});

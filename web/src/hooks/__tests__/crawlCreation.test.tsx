import { act, renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useResourceCreation } from "../resourceCreation";
import { crawlConfig, crawlId, crawlJob, crawlOperation } from "@/test/crawl-fixtures";
import type { Operation } from "@/types/control-api.generated";

const fetcher = vi.fn();
const response = (value: unknown) => new Response(JSON.stringify(value));
const accepted = (changes: Partial<Operation> = {}) => new Response(JSON.stringify({ ...crawlOperation, ...changes }), { status: 202, headers: { Location: `/api/v1/operations/${crawlOperation.id}` } });
const posts = () => fetcher.mock.calls.filter(([, init]) => init.method === "POST");
const jobReads = () => fetcher.mock.calls.filter(([url]) => url === `/api/v1/crawl/${crawlId}/status`);
const clients: QueryClient[] = [];
let submit: (init: RequestInit) => Promise<Response>, observe: (init: RequestInit) => Promise<Response>, read: () => Promise<Response>;
function show(client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: Infinity }, mutations: { retry: false } } })) {
    clients.push(client);
    const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    return { ...renderHook(() => useResourceCreation("start_crawl"), { wrapper }), client };
}
beforeEach(() => {
    submit = async () => accepted(); observe = async () => response(crawlOperation); read = async () => response(crawlJob);
    fetcher.mockReset().mockImplementation((url: string, init: RequestInit) => {
        if (url === "/api/v1/crawl" && init.method === "POST") return submit(init);
        if (url === `/api/v1/operations/${crawlOperation.id}`) return observe(init);
        if (url === `/api/v1/crawl/${crawlId}/status`) return read();
        throw new Error(`Unexpected request ${url}`);
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => { for (const client of clients.splice(0)) client.clear(); vi.useRealTimers(); vi.unstubAllGlobals(); });

describe("crawl creation using the shared attempt journal", () => {
    it("retries a lost response with the exact key and frozen credentials, rejecting a replacement draft", async () => {
        submit = async () => { throw new TypeError("private network diagnostics"); };
        const { result, client } = show();
        const draft = { ...structuredClone(crawlConfig), headers: { Authorization: ["private-token"] }, cookies: { sid: "private-cookie" } };
        await act(async () => { await expect(result.current.mutateAsync(draft)).rejects.toThrow("Acceptance is unknown"); });
        const first = posts()[0]![1]; draft.headers.Authorization = ["changed-token"]; draft.target_url = "https://other.test/";
        await act(async () => { await expect(result.current.mutateAsync(draft)).rejects.toThrow("draft changed"); });
        expect(posts()).toHaveLength(1);
        submit = async () => accepted();
        await act(async () => { expect(await result.current.retry()).toEqual(crawlJob); });
        expect(posts()).toHaveLength(2); expect(posts()[1]![1].headers).toEqual(first.headers); expect(posts()[1]![1].body).toBe(first.body);
        expect(JSON.stringify(sessionStorage)).not.toMatch(/private-token|private-cookie|changed-token/);
        expect(JSON.stringify(client.getQueryCache().getAll().map(query => ({ key: query.queryKey, data: query.state.data })))).not.toMatch(/private-token|private-cookie/);
    });
    it("waits for completion before reading the job, then resumes with GET only after a failed observation", async () => {
        submit = async () => accepted({ status: "QUEUED" }); observe = async () => { throw new TypeError("lost read"); };
        const { result, client } = show();
        await act(async () => { await expect(result.current.mutateAsync(crawlConfig)).rejects.toThrow("updates could not be read"); });
        await waitFor(() => expect(result.current.receipt?.status).toBe("QUEUED")); expect(jobReads()).toHaveLength(0);
        observe = async () => response(crawlOperation);
        await act(async () => { expect(await result.current.retry()).toEqual(crawlJob); });
        expect(posts()).toHaveLength(1); await waitFor(() => expect(result.current.receipt?.status).toBe("COMPLETED"));
        expect(client.getQueryData(["crawl", crawlId])).toEqual(crawlJob); expect(crawlJob.status).toBe("RUNNING");
    });
    it("keeps the last valid receipt when COMPLETED has no resource ID and resumes without a second POST", async () => {
        submit = async () => accepted({ status: "QUEUED", resource_id: undefined }); observe = async () => response({ ...crawlOperation, resource_id: undefined });
        const { result } = show();
        await act(async () => { await expect(result.current.mutateAsync(crawlConfig)).rejects.toThrow("updates could not be read"); });
        await waitFor(() => expect(result.current.receipt?.status).toBe("QUEUED")); expect(jobReads()).toHaveLength(0);
        observe = async () => response(crawlOperation);
        await act(async () => { await result.current.retry(); }); expect(posts()).toHaveLength(1);
    });
    it.each(["FAILED", "INTERRUPTED"] as const)("retains a %s receipt without loading or stopping a job", async status => {
        submit = async () => accepted({ status, error_code: "CRAWLER_BUSY" }); const { result } = show();
        await act(async () => { await expect(result.current.mutateAsync(crawlConfig)).rejects.toThrow("Another crawl is active"); });
        await act(async () => { await expect(result.current.retry()).rejects.toThrow("CRAWLER_BUSY"); });
        expect(posts()).toHaveLength(1); expect(jobReads()).toHaveLength(0);
    });
    it("restores safe receipts without an automatic request and continues with GET only", async () => {
        sessionStorage.setItem("ffuuzz.crawl-creation.v1:start_crawl", JSON.stringify({ key: "retained-key", receipt: { ...crawlOperation, status: "QUEUED", result: { credentials: "private-value" } } }));
        const { result } = show(); expect(result.current.hasDraft).toBe(false); expect(fetcher).not.toHaveBeenCalled();
        await act(async () => { expect(await result.current.retry()).toEqual(crawlJob); });
        expect(posts()).toHaveLength(0); expect(JSON.stringify(sessionStorage)).not.toContain("private-value");
    });
    it("never attaches new settings to a restored key whose request is no longer in memory", async () => {
        sessionStorage.setItem("ffuuzz.crawl-creation.v1:start_crawl", JSON.stringify({ key: "unknown-key" })); const { result } = show();
        await act(async () => { await expect(result.current.retry()).rejects.toThrow("Acceptance is unknown"); });
        await act(async () => { await expect(result.current.mutateAsync(crawlConfig)).rejects.toThrow("original draft"); });
        expect(fetcher).not.toHaveBeenCalled();
        act(() => result.current.newAttempt());
        await act(async () => { await result.current.mutateAsync(crawlConfig); }); expect(posts()).toHaveLength(1);
        expect(posts()[0]![1].headers["idempotency-key"]).not.toBe("unknown-key");
    });
    it.each(["pause", "unmount"] as const)("aborts only observation on %s and continues the retained receipt", async action => {
        let signal: AbortSignal | undefined;
        submit = async () => accepted({ status: "QUEUED" });
        observe = async init => { signal = init.signal as AbortSignal; return new Promise(() => {}); };
        const first = show(); let failure: Error | undefined;
        act(() => { void first.result.current.mutateAsync(crawlConfig).catch(error => { failure = error; }); });
        await waitFor(() => expect(signal).toBeDefined());
        act(() => { if (action === "pause") first.result.current.pause(); else first.unmount(); });
        await waitFor(() => expect(failure?.message).toContain("Checking paused")); expect(signal?.aborted).toBe(true);
        observe = async () => response(crawlOperation); const second = show(first.client);
        await act(async () => { await second.result.current.retry(); }); expect(posts()).toHaveLength(1);
        expect(fetcher.mock.calls.some(([url]) => /stop|cancel/.test(url))).toBe(false);
    });
    it.each(["headers", "body"] as const)("bounds a lost acknowledgement %s and retries exactly the original submission", async stage => {
        vi.useFakeTimers(); let signal: AbortSignal | undefined;
        submit = async init => { signal = init.signal as AbortSignal; return stage === "headers" ? new Promise(() => {}) : Object.defineProperty(accepted(), "json", { value: () => new Promise(() => {}) }); };
        const { result } = show(); let failure: Error | undefined;
        act(() => { void result.current.mutateAsync(crawlConfig).catch(error => { failure = error; }); });
        await act(async () => { await vi.advanceTimersByTimeAsync(10_010); });
        expect(failure?.message).toContain("Acceptance is unknown"); expect(signal?.aborted).toBe(true); const original = posts()[0]![1];
        submit = async () => accepted(); await act(async () => { await result.current.retry(); });
        expect(posts()).toHaveLength(2); expect(posts()[1]![1].body).toBe(original.body); expect(posts()[1]![1].headers).toEqual(original.headers);
    });
    it("bounds receipt polling, keeping its identity for explicit continuation", async () => {
        vi.useFakeTimers(); submit = async () => accepted({ status: "QUEUED" }); observe = async () => response({ ...crawlOperation, status: "RUNNING" });
        const { result } = show(); let failure: Error | undefined;
        act(() => { void result.current.mutateAsync(crawlConfig).catch(error => { failure = error; }); });
        await act(async () => { await vi.advanceTimersByTimeAsync(300_010); });
        expect(failure?.message).toContain("Checking timed out"); expect(result.current.receipt?.status).toBe("RUNNING"); expect(jobReads()).toHaveLength(0);
        observe = async () => response(crawlOperation); await act(async () => { await result.current.retry(); }); expect(posts()).toHaveLength(1);
    });
    it("retries only the job read when its identity is invalid after completed creation", async () => {
        read = async () => response({ ...crawlJob, id: "wrong-job" }); const { result } = show();
        await act(async () => { await expect(result.current.mutateAsync(crawlConfig)).rejects.toThrow("crawl could not be loaded"); });
        await waitFor(() => expect(result.current.receipt?.status).toBe("COMPLETED")); read = async () => response(crawlJob);
        await act(async () => { expect(await result.current.retry()).toEqual(crawlJob); }); expect(posts()).toHaveLength(1);
    });
});

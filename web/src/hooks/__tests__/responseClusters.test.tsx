import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, renderHook } from "@testing-library/react";
import { focusManager, QueryClientProvider } from "@tanstack/react-query";
import { createTestQueryClient } from "@/test/test-utils";
import { useResponseClusterItems, useResponseClusterRun } from "@/hooks/responseClusters";
import { responseClusterItem, responseClusterRun } from "@/test/response-cluster-fixtures";

const fetcher = vi.fn(); const reply = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value });
async function tick(ms = 1) { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); }
function setup<T>(hook: () => T) { const client = createTestQueryClient(); const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>; return { client, ...renderHook(hook, { wrapper }) }; }
beforeEach(() => { vi.useFakeTimers(); fetcher.mockReset().mockImplementation(async (url: string) => reply(url.includes("/items?") ? [responseClusterItem] : url.includes("?limit=") ? [responseClusterRun] : responseClusterRun)); vi.stubGlobal("fetch", fetcher); });
afterEach(() => { focusManager.setFocused(undefined); vi.useRealTimers(); vi.unstubAllGlobals(); });

describe("Immutable offline cluster queries", () => {
    it("reads selected receipts without history, polling or writes on focus, time or unmount", async () => {
        const view = setup(() => ({ run: useResponseClusterRun("cluster-run-1"), items: useResponseClusterItems("cluster-run-1", 50) })); await tick(); expect(view.result.current.run.data?.status).toBe("completed"); expect(fetcher).toHaveBeenCalledTimes(2);
        await tick(40_000); focusManager.setFocused(false); focusManager.setFocused(true); await tick(); expect(fetcher).toHaveBeenCalledTimes(2); expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true); view.unmount(); await tick(40_000); expect(fetcher).toHaveBeenCalledTimes(2);
    });
    it("preserves read errors and request IDs until manual refresh without background retries", async () => {
        fetcher.mockResolvedValueOnce(reply({ error: "UNAVAILABLE", message: "Saved result unavailable", request_id: "cluster-read-id" }, 503)); const view = setup(() => useResponseClusterRun("cluster-run-1")); await tick(); expect(view.result.current.error).toMatchObject({ requestId: "cluster-read-id" }); await tick(40_000); expect(fetcher).toHaveBeenCalledTimes(1); await act(async () => { await view.result.current.refetch(); }); await tick(); expect(view.result.current.data).toEqual(responseClusterRun); expect(fetcher).toHaveBeenCalledTimes(2);
    });
});

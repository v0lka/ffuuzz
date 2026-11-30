import { beforeEach, afterEach, describe, expect, it, vi } from "vitest";
import { act, renderHook } from "@testing-library/react";
import { QueryClientProvider } from "@tanstack/react-query";
import { createTestQueryClient } from "@/test/test-utils";
import { REPRODUCTION_POLL_LIMIT_MS, useFinding } from "@/hooks/queries";
import { findingFixture } from "@/test/finding-fixtures";
import { assessmentKeys } from "@/hooks/assessment";

const fetchMock = vi.fn();
async function tick(milliseconds = 0) { await act(async () => { await vi.advanceTimersByTimeAsync(milliseconds); }); }
function setup(id = "f1") {
    const client = createTestQueryClient();
    const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    return { client, ...renderHook(({ findingId }) => useFinding(findingId), { initialProps: { findingId: id }, wrapper }) };
}

beforeEach(() => {
    vi.useFakeTimers();
    fetchMock.mockReset().mockImplementation(async (url: string) => ({ ok: true, status: 200, json: async () => ({ ...findingFixture, id: url.split("/").pop(), reproduce_status: "ENQUEUED" }) }));
    vi.stubGlobal("fetch", fetchMock);
});
afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals(); });

describe("bounded reproduction polling", () => {
    it("stops automatic reads after two minutes while preserving the pending server status", async () => {
        const view = setup();
        await tick(1);
        expect(view.result.current.data?.reproduce_status).toBe("ENQUEUED");
        await tick(REPRODUCTION_POLL_LIMIT_MS + 10);
        expect(view.result.current.reproductionPollingExpired).toBe(true);
        const calls = fetchMock.mock.calls.length;
        await tick(30_000);
        expect(fetchMock).toHaveBeenCalledTimes(calls);
        expect(view.result.current.data?.reproduce_status).toBe("ENQUEUED");
        await act(async () => { await view.result.current.refetch(); });
        expect(fetchMock).toHaveBeenCalledTimes(calls + 1);
    });

    it("stops at a terminal status and cancels timers on unmount", async () => {
        const view = setup();
        await tick(1);
        view.client.setQueryDefaults(assessmentKeys.features("f1"), { gcTime: Infinity });
        view.client.setQueryDefaults(assessmentKeys.reviews("f1"), { gcTime: Infinity });
        view.client.setQueryData(assessmentKeys.features("f1"), { input_sha256: "previous-input" });
        view.client.setQueryData(assessmentKeys.reviews("f1"), { pages: [[{ revision: 1, input_sha256: "reviewed-input" }]], pageParams: [0] });
        fetchMock.mockImplementation(async (url: string) => ({ ok: true, status: 200, json: async () => ({ ...findingFixture, id: url.split("/").pop(), reproduce_status: "NOT_REPRODUCED" }) }));
        await tick(2_010);
        expect(view.result.current.data?.reproduce_status).toBe("NOT_REPRODUCED");
        expect(view.client.getQueryState(assessmentKeys.features("f1"))?.isInvalidated).toBe(true);
        expect(view.client.getQueryState(assessmentKeys.reviews("f1"))?.isInvalidated).toBe(false);
        expect(view.client.getQueryData(assessmentKeys.reviews("f1"))).toMatchObject({ pages: [[{ input_sha256: "reviewed-input" }]] });
        const calls = fetchMock.mock.calls.length;
        await tick(5_000);
        expect(fetchMock).toHaveBeenCalledTimes(calls);
        view.unmount();
        await tick(REPRODUCTION_POLL_LIMIT_MS);
        expect(fetchMock).toHaveBeenCalledTimes(calls);
    });

    it("cancels the previous finding polling cycle when navigating", async () => {
        const view = setup();
        await tick(1);
        view.rerender({ findingId: "f2" });
        await tick(1);
        await tick(4_010);
        const urls = fetchMock.mock.calls.map(([url]) => url);
        expect(urls.filter(url => url === "/api/v1/findings/f1")).toHaveLength(1);
        expect(urls.filter(url => url === "/api/v1/findings/f2").length).toBeGreaterThan(1);
        view.unmount();
        const calls = fetchMock.mock.calls.length;
        await tick(5_000);
        expect(fetchMock).toHaveBeenCalledTimes(calls);
    });
});

// Inconclusive attempts are terminal while their formal finding status stays unchanged.
it("stops pending polling at INCONCLUSIVE and refreshes evidence", async () => {
    const view = setup(); await tick(1);
    view.client.setQueryDefaults(assessmentKeys.features("f1"), { gcTime: Infinity });
    view.client.setQueryData(assessmentKeys.features("f1"), { input_sha256: "previous" });
    fetchMock.mockImplementation(async () => ({ ok: true, status: 200, json: async () => ({ ...findingFixture, id: "f1", reproduce_status: "INCONCLUSIVE" }) }));
    await tick(2010); expect(view.result.current.data?.reproduce_status).toBe("INCONCLUSIVE"); expect(view.result.current.data?.status).toBe("UNCONFIRMED");
    expect(view.client.getQueryState(assessmentKeys.features("f1"))?.isInvalidated).toBe(true);
    const count = fetchMock.mock.calls.length; await tick(20_000); expect(fetchMock).toHaveBeenCalledTimes(count); view.unmount();
});

import { beforeEach, afterEach, describe, it, expect, vi } from "vitest";
import { render, screen, act, waitFor, within } from "@/test/test-utils";
import { DashboardVisualization } from "@/components/DashboardVisualization";
import { visualizationFixture } from "@/test/visualization-fixtures";
import { campaignFixture, statsFixture } from "@/test/api-fixtures";
import type { ControlTrends } from "@/types/trends";
let source: EventSource;
const close = vi.fn();
const fetcher = vi.fn();
beforeEach(() => {
    close.mockClear();
    vi.spyOn(globalThis, "EventSource").mockImplementation(function () {
        source = { onopen: null, onmessage: null, onerror: null, close, addEventListener: vi.fn() } as unknown as EventSource; return source;
    });
    fetcher.mockReset().mockImplementation(async (url: string) => {
        const campaign = { ...campaignFixture, id: "c1", name: "Persisted campaign", status: "RUNNING" };
        const value = url.includes("/visualization") ? { campaign_id: "c1", status: "RUNNING", visualization: visualizationFixture() } : url.includes("/timeline?") ? { campaign_id: "c1", items: [], limit: 50, offset: 0 } : url.includes("/campaigns?") ? [campaign] : campaign;
        return { ok: true, status: 200, json: async () => value };
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals(); });
describe("Dashboard live visualization", () => {
    it("renders persisted history on load, then replaces it with nested SSE snapshots without browser storage", async () => {
        const view = render(<DashboardVisualization />, { initialEntries: ["/ui"] });
        const graph = await screen.findByRole("figure", { name: "Tests/sec" });
        expect(graph).toHaveTextContent("3/sec");
        await waitFor(() => expect(source).toBeDefined());
        const visual = visualizationFixture({ points: [{ at: "2026-10-16T10:00:03Z", interval_seconds: 1, tests_total: 10, findings_total: 1, requests_sent: 12, tests_per_sec: 8, findings_per_sec: 0 }] });
        const stats = { ...statsFixture, campaign_id: "c1", execution: { visualization: visual } };
        act(() => { source.onopen?.(new Event("open")); source.onmessage?.(new MessageEvent("message", { data: JSON.stringify(stats) })); });
        await waitFor(() => expect(within(screen.getByRole("figure", { name: "Tests/sec" })).getAllByText(/8\/sec/).length).toBeGreaterThan(0));
        expect(screen.getByText("Live via SSE")).toBeInTheDocument();
        expect(localStorage.length).toBe(0); expect(sessionStorage.length).toBe(0);
        view.unmount(); expect(close).toHaveBeenCalled();
    });
    it("loads control trends from REST and replaces their epoch through the existing SSE stream", async () => {
        const trends: ControlTrends = { enabled: true, method: "ewma", alpha: 0.2, warmup: 12, epoch: 1, observations: 15, ignored: 0, dropped_scopes: 0, signals: 1, recoveries: 0, scopes: [{ scope: "b".repeat(64), samples: 15, phase: "monitoring", baseline_ms: 10, baseline_stddev_ms: 2, baseline_error_rate: 0, latency_ewma_ms: 50, error_ewma: 0, latency_limit_ms: 30, error_limit: 0.2, latency_active: true, errors_active: false }] };
        const initial = fetcher.getMockImplementation()!;
        fetcher.mockImplementation(async (url: string) => url.endsWith("/stats") ? { ok: true, status: 200, json: async () => ({ ...statsFixture, campaign_id: "c1", execution: { trends } }) } : initial(url));
        render(<DashboardVisualization />, { initialEntries: ["/ui"] });
        await screen.findByText("Latency signal"); expect(screen.getByText(/epoch 1/)).toBeInTheDocument();
        act(() => { source.onopen?.(new Event("open")); source.onmessage?.(new MessageEvent("message", { data: JSON.stringify({ ...statsFixture, campaign_id: "c1", execution: { trends: { ...trends, epoch: 2, scopes: [{ ...trends.scopes![0], phase: "warming", samples: 1 }] } } }) })); });
        await screen.findByText(/epoch 2/); expect(screen.getByText("warming · 1/12")).toBeInTheDocument();
        expect(screen.queryByText("Latency signal")).not.toBeInTheDocument(); expect(screen.queryByText(/50.0 ms/)).not.toBeInTheDocument();
        expect(screen.getByText("Live via SSE")).toBeInTheDocument(); expect(fetcher.mock.calls.every(([, init]) => !init?.method || init.method === "GET")).toBe(true);
    });
});

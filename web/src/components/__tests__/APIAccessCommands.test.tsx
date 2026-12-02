import { afterEach, expect, it, vi } from "vitest";
import { act, fireEvent, render, renderHook, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { APIAccess } from "@/components/APIAccess";
import { defaultCampaignConfig } from "@/utils/campaignConfig";
import { setAPIToken } from "@/api/access";
import { useAutopilotCommand } from "@/hooks/autopilot";
import { useCampaignCreation } from "@/hooks/campaignCreation";
const clients: QueryClient[] = [];
const body = { goal: "Synthetic review task", backend_id: "default" };
function setup() {
    const client = new QueryClient({
        defaultOptions: { queries: { retry: false, gcTime: Infinity }, mutations: { retry: false } },
    });
    clients.push(client);
    const wrapper = ({ children }: { children: React.ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );
    const fetcher = vi.fn(async (url: string, _init?: RequestInit) => {
        if (url === "/healthz") return new Response("{}", { status: 200 });
        throw new TypeError("Synthetic lost receipt");
    });
    vi.stubGlobal("fetch", fetcher);
    render(<APIAccess />, { wrapper });
    return { client, wrapper, fetcher, posts: () => fetcher.mock.calls.filter(([, init]) => init?.method === "POST") };
}
async function applyToken() {
    if (!screen.queryByLabelText("API token")) fireEvent.click(screen.getByRole("button", { name: "API access" }));
    fireEvent.change(screen.getByLabelText("API token"), { target: { value: "synthetic-review-token" } });
    fireEvent.click(screen.getByRole("button", { name: "Check and apply" }));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Check and apply" })).toBeNull());
}
afterEach(() => {
    for (const c of clients.splice(0)) c.clear();
    setAPIToken("");
    vi.unstubAllGlobals();
});
it("keeps an unknown Autopilot command identity and frozen body when a retry gets 401", async () => {
    const { wrapper, posts, fetcher } = setup();
    const h = renderHook(() => useAutopilotCommand("create"), { wrapper });
    await act(async () => {
        await h.result.current.submit(body).catch(() => undefined);
    });
    await waitFor(() => expect(h.result.current.unknown).toBe(true));
    const original = new Headers(posts()[0]![1]!.headers).get("Idempotency-Key");
    fetcher.mockResolvedValueOnce(Response.json({ error: "AUTHENTICATION_REQUIRED", message: "Token required" }, { status: 401 }));
    await act(async () => { await h.result.current.retry().catch(() => undefined); });
    expect(h.result.current.unknown).toBe(true);
    await applyToken();
    await waitFor(() => expect(h.result.current.attempt).not.toBeNull());
    await act(async () => {
        await h.result.current.submit({ ...body, goal: "Edited after the lost receipt" }).catch(() => undefined);
    });
    expect(posts()).toHaveLength(3);
    for (const [, init] of posts()) {
        expect(init!.body).toBe(posts()[0]![1]!.body);
        expect(new Headers(init!.headers).get("Idempotency-Key")).toBe(original);
    }
});
it("keeps campaign creation identity and draft when API access changes", async () => {
    const { wrapper, posts } = setup();
    const h = renderHook(() => useCampaignCreation("create_campaign"), { wrapper });
    const draft = {
        name: "Synthetic review",
        recording_ids: ["synthetic-recording"],
        config: structuredClone(defaultCampaignConfig),
    };
    await act(async () => {
        await h.result.current.mutateAsync(draft).catch(() => undefined);
    });
    await waitFor(() => expect(h.result.current.attempt).not.toBeNull());
    const original = new Headers(posts()[0]![1]!.headers).get("Idempotency-Key");
    await applyToken();
    await waitFor(() => expect(h.result.current.attempt).not.toBeNull());
    await act(async () => {
        await h.result.current.mutateAsync(draft).catch(() => undefined);
    });
    expect(posts()[1]![1]!.body).toBe(posts()[0]![1]!.body);
    expect(posts()).toHaveLength(2);
    expect(new Headers(posts()[1]![1]!.headers).get("Idempotency-Key")).toBe(original);
});

import { afterEach, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import CampaignsPage from "../CampaignsPage";
import { createTestQueryClient } from "@/test/test-utils";
import { campaignFixture } from "@/test/api-fixtures";
import { queryKeys } from "@/hooks/queries";
import { useRenameCampaign } from "@/hooks/useRenameCampaign";

afterEach(() => { vi.unstubAllGlobals(); vi.restoreAllMocks(); });
const params = { status: undefined, limit: 20, offset: 0 };
const firstRead = Date.parse("2026-11-29T10:00:00Z"), secondRead = firstRead + 60000;
function Rename() {
    const rename = useRenameCampaign(campaignFixture.id);
    return <button onClick={() => rename.mutate("New campaign name")}>Rename fixture</button>;
}
function show(rename = false) {
    const client = createTestQueryClient();
    render(<QueryClientProvider client={client}><MemoryRouter><CampaignsPage />{rename && <Rename />}</MemoryRouter></QueryClientProvider>);
    return client;
}
const timestamp = () => screen.getByText(/Last successful read/).querySelector("time")?.getAttribute("datetime");

it("updates on demand, retains the last successful timestamp after errors and ignores cache-only edits", async () => {
    const now = vi.spyOn(Date, "now").mockReturnValue(firstRead);
    const fetcher = vi.fn().mockResolvedValue(Response.json([campaignFixture])); vi.stubGlobal("fetch", fetcher);
    const client = show();
    await screen.findByRole("link", { name: "Campaign" });
    await waitFor(() => expect(timestamp()).toBe(new Date(firstRead).toISOString()));
    now.mockReturnValue(secondRead);
    act(() => { client.setQueryData(queryKeys.campaigns.list(params), [{ ...campaignFixture, name: "Cache-only name" }]); });
    await screen.findByRole("link", { name: "Cache-only name" });
    expect(timestamp()).toBe(new Date(firstRead).toISOString());
    fetcher.mockResolvedValue(Response.json({ error: "UNAVAILABLE", message: "Fixture read failed", request_id: "refresh-fixture" }, { status: 503 }));
    fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Fixture read failed");
    expect(timestamp()).toBe(new Date(firstRead).toISOString());
    fetcher.mockResolvedValue(Response.json([{ ...campaignFixture, status: "FINISHED" }]));
    fireEvent.click(await screen.findByRole("button", { name: "Refresh" }));
    await screen.findByText("FINISHED");
    expect(timestamp()).toBe(new Date(secondRead).toISOString());
    expect(fetcher).toHaveBeenCalledTimes(3);
    expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
});

it("disables refresh during a read and does not show a previous filter's read time", async () => {
    vi.spyOn(Date, "now").mockReturnValue(firstRead);
    let finish!: (value: Response) => void;
    const fetcher = vi.fn().mockImplementation(() => new Promise<Response>(resolve => { finish = resolve; })); vi.stubGlobal("fetch", fetcher);
    show();
    expect(screen.getByRole("button", { name: "Refreshing…" })).toBeDisabled();
    expect(screen.getByText("The list has not been read successfully yet.")).toBeVisible();
    await act(async () => { finish(Response.json([campaignFixture])); });
    await screen.findByRole("button", { name: "Refresh" });
    expect(timestamp()).toBe(new Date(firstRead).toISOString());
    fireEvent.change(screen.getByLabelText("Filter campaigns by status"), { target: { value: "FAILED" } });
    await waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    expect(screen.getByText("The list has not been read successfully yet.")).toBeVisible();
    await act(async () => { finish(Response.json([])); });
    await screen.findByText("No matching campaigns");
    expect(timestamp()).toBe(new Date(firstRead).toISOString());
    expect(fetcher.mock.calls[1]![0]).toContain("status=FAILED");
});

it("keeps refresh disabled throughout an optimistic rename, then reads the confirmed name", async () => {
    const now = vi.spyOn(Date, "now").mockReturnValue(firstRead);
    let finish!: (value: Response) => void, renamed = false;
    const fetcher = vi.fn(async (_url: string, init: RequestInit) => {
        if (init.method === "POST") return new Promise<Response>(resolve => { finish = resolve; });
        return Response.json([{ ...campaignFixture, name: renamed ? "New campaign name" : "Campaign" }]);
    }); vi.stubGlobal("fetch", fetcher);
    show(true);
    await screen.findByRole("link", { name: "Campaign" });
    now.mockReturnValue(secondRead);
    fireEvent.click(screen.getByRole("button", { name: "Rename fixture" }));
    await screen.findByRole("link", { name: "New campaign name" });
    const refresh = screen.getByRole("button", { name: "Refresh" });
    expect(refresh).toBeDisabled(); fireEvent.click(refresh);
    expect(fetcher.mock.calls.filter(([, init]) => init.method === "GET")).toHaveLength(1);
    expect(timestamp()).toBe(new Date(firstRead).toISOString());
    renamed = true;
    await act(async () => { finish(Response.json({ ...campaignFixture, name: "New campaign name" })); });
    await waitFor(() => expect(screen.getByRole("button", { name: "Refresh" })).toBeEnabled());
    expect(timestamp()).toBe(new Date(secondRead).toISOString());
    expect(screen.getByRole("link", { name: "New campaign name" })).toBeVisible();
});

it("does not mark a cancelled read as successful when a rename supersedes it", async () => {
    const now = vi.spyOn(Date, "now").mockReturnValue(firstRead);
    let readFinish!: (value: Response) => void, renameFinish!: (value: Response) => void, reads = 0, readSignal: AbortSignal | null | undefined;
    const fetcher = vi.fn(async (_url: string, init: RequestInit) => {
        if (init.method === "POST") return new Promise<Response>(resolve => { renameFinish = resolve; });
        reads++;
        if (reads === 2) { readSignal = init.signal; return new Promise<Response>(resolve => { readFinish = resolve; }); }
        return Response.json([campaignFixture]);
    }); vi.stubGlobal("fetch", fetcher);
    show(true);
    await screen.findByRole("link", { name: "Campaign" });
    fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
    await waitFor(() => expect(reads).toBe(2));
    fireEvent.click(screen.getByRole("button", { name: "Rename fixture" }));
    await screen.findByRole("link", { name: "New campaign name" });
    expect(readSignal?.aborted).toBe(true);
    now.mockReturnValue(secondRead);
    await act(async () => { readFinish(Response.json([campaignFixture])); });
    expect(timestamp()).toBe(new Date(firstRead).toISOString());
    expect(screen.getByRole("link", { name: "New campaign name" })).toBeVisible();
    await act(async () => { renameFinish(Response.json({ ...campaignFixture, name: "New campaign name" })); });
    await waitFor(() => expect(screen.getByRole("button", { name: "Refresh" })).toBeEnabled());
});

import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, Link, Outlet, RouterProvider, useParams } from "react-router-dom";
import CampaignCreatePage from "../CampaignCreatePage";
import { createTestQueryClient } from "@/test/test-utils";
import { campaignFixture, recordingFixture } from "@/test/api-fixtures";
import { createdCampaignId, creationFixture } from "@/test/campaign-creation-fixtures";
import { campaignCommandResponse } from "@/test/campaign-command-fixtures";

let router: ReturnType<typeof createMemoryRouter> | undefined;
let client: ReturnType<typeof createTestQueryClient> | undefined;
let mode: "success" | "unknown" | "accepted";
let observation: AbortSignal | undefined;
const fetcher = vi.fn();

function Shell() { return <><Link to="/campaigns">Leave setup</Link><Outlet /></>; }
function Destination() { return <h1>Created campaign {useParams().id}</h1>; }
function show() {
    router = createMemoryRouter([{ element: <Shell />, children: [
        { path: "/campaigns/new", element: <CampaignCreatePage /> },
        { path: "/campaigns", element: <><h1>Saved campaigns</h1><Link to="/campaigns/new">Continue setup</Link></> },
        { path: "/campaigns/:id", element: <Destination /> },
    ] }], { basename: "/ui", initialEntries: ["/ui/campaigns", "/ui/campaigns/new"] });
    client = createTestQueryClient();
    render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>);
}
async function edit() {
    fireEvent.change(await screen.findByLabelText("Campaign name"), { target: { value: "Unsaved campaign" } });
    fireEvent.click(screen.getByRole("checkbox", { name: /recording-1/ }));
}
async function review() {
    await edit();
    for (let index = 0; index < 4; index++) {
        fireEvent.click(screen.getByRole("button", { name: /^Next$/ }));
        await screen.findByRole("heading", { name: new RegExp(`Step ${index + 2} of 6:`) });
    }
    fireEvent.click(screen.getByRole("button", { name: "Review configuration" }));
    await screen.findByRole("region", { name: "Validated campaign review" });
}
function unload() {
    const event = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(event);
    return event.defaultPrevented;
}
const writes = () => fetcher.mock.calls.filter(([url, init]) => url === "/api/v1/campaigns" && init.method === "POST");

beforeEach(() => {
    mode = "success"; observation = undefined;
    fetcher.mockReset().mockImplementation(async (url: string, init: RequestInit = {}) => {
        if (url.includes("/recordings?")) return Response.json([{ ...recordingFixture, entry_count: 1 }]);
        if (url === "/api/v1/llm/backends") return Response.json({ backends: [] });
        if (url.includes("/catalog/")) return Response.json({ categories: [] });
        if (url.endsWith("/validate")) return Response.json(JSON.parse(String(init.body)));
        if (url === "/api/v1/campaigns" && init.method === "POST") {
            if (mode === "unknown") throw new TypeError("Lost response");
            return campaignCommandResponse({ ...creationFixture, status: mode === "accepted" ? "QUEUED" : "COMPLETED" });
        }
        if (url === `/api/v1/campaigns/${createdCampaignId}`) return Response.json({ ...campaignFixture, id: createdCampaignId, status: "CREATED" });
        if (url.includes("/operations/")) {
            observation = init.signal as AbortSignal;
            return new Promise((_resolve, reject) => observation!.addEventListener("abort", () => reject(new DOMException("Paused", "AbortError")), { once: true }));
        }
        throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => {
    cleanup(); router?.dispose(); router = undefined; client?.clear(); client = undefined;
    vi.unstubAllGlobals();
});

it("protects an edited wizard on route exit and Back while keeping a pristine wizard unblocked", async () => {
    show(); await screen.findByLabelText("Campaign name");
    expect(unload()).toBe(false);
    await edit();
    expect(unload()).toBe(true);
    fireEvent.click(screen.getByRole("link", { name: "Leave setup" }));
    fireEvent.click(await screen.findByRole("button", { name: "Stay" }));
    expect(screen.getByLabelText("Campaign name")).toHaveValue("Unsaved campaign");
    expect(screen.getByRole("checkbox", { name: /recording-1/ })).toBeChecked();
    await act(async () => { await router!.navigate(-1); });
    fireEvent.click(await screen.findByRole("button", { name: "Leave without saving" }));
    await screen.findByRole("heading", { name: "Saved campaigns" });
    expect(writes()).toHaveLength(0);
});

it("does not block successful creation navigation with an unsaved draft warning", async () => {
    show(); await review();
    fireEvent.click(screen.getByRole("button", { name: /^Create Campaign$/ }));
    await screen.findByRole("heading", { name: `Created campaign ${createdCampaignId}` });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(writes()).toHaveLength(1);
});

it("retains the unknown attempt and frozen request when leaving and reopening setup", async () => {
    mode = "unknown"; show(); await review();
    fireEvent.click(screen.getByRole("button", { name: /^Create Campaign$/ }));
    await screen.findByRole("button", { name: "Retry same creation attempt" });
    const first = writes()[0]![1];
    expect(unload()).toBe(false);
    fireEvent.click(screen.getByRole("link", { name: "Leave setup" }));
    await screen.findByRole("heading", { name: "Saved campaigns" });
    expect(screen.queryByRole("dialog")).toBeNull();
    fireEvent.click(screen.getByRole("link", { name: "Continue setup" }));
    const retry = await screen.findByRole("button", { name: "Retry same creation attempt" });
    mode = "success"; fireEvent.click(retry);
    await screen.findByRole("heading", { name: `Created campaign ${createdCampaignId}` });
    expect(writes()).toHaveLength(2);
    expect(writes()[1]![1].body).toBe(first.body);
    expect(writes()[1]![1].headers).toEqual(first.headers);
});

it("allows leaving accepted creation while retaining its receipt and only stopping local observation", async () => {
    mode = "accepted"; show(); await review();
    fireEvent.click(screen.getByRole("button", { name: /^Create Campaign$/ }));
    await waitFor(() => expect(observation).toBeDefined());
    fireEvent.click(screen.getByRole("link", { name: "Leave setup" }));
    await screen.findByRole("heading", { name: "Saved campaigns" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(observation!.aborted).toBe(true);
    const saved = JSON.parse(sessionStorage.getItem("ffuuzz.campaign-creation.v1:create_campaign")!);
    expect(saved.receipt.id).toBe(creationFixture.id);
    expect(saved.receipt.status).toBe("QUEUED");
    expect(writes()).toHaveLength(1);
    expect(fetcher.mock.calls.some(([url]) => url.endsWith("/stop") || url.endsWith("/cancel"))).toBe(false);
});

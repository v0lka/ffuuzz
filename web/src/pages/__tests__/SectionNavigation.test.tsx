import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClientProvider } from "@tanstack/react-query";
import { createBrowserRouter, RouterProvider } from "react-router-dom";
import Layout from "@/components/Layout";
import AutopilotTaskPage from "../AutopilotTaskPage";
import ConfigPage from "../ConfigPage";
import { createTestQueryClient } from "@/test/test-utils";
import { configFixture, runtimeSettingsFixture } from "@/test/config-fixtures";
import { autopilotFixture, autopilotTaskID } from "@/test/autopilot-fixtures";
import { setAPIToken } from "@/api/access";

let router: ReturnType<typeof createBrowserRouter> | undefined;
afterEach(() => {
    cleanup(); router?.dispose(); router = undefined;
    setAPIToken(""); vi.unstubAllGlobals(); vi.restoreAllMocks();
    window.history.replaceState({ idx: 0 }, "", "/");
});

function show(path = `/ui/autopilot/${autopilotTaskID}`, pendingTask?: Promise<Response>) {
    const fetcher = vi.fn(async (url: string, init?: RequestInit) => {
        if (url === "/healthz") return Response.json({ status: "ok", db: "ok", time: "2026-11-29T10:00:00Z" });
        if (url.endsWith("/runtime")) return Response.json({ ...runtimeSettingsFixture, fields: { ...runtimeSettingsFixture.fields, autopilot_enabled: { effective: "true", source: "default" } } });
        if (url === "/api/v1/config") return Response.json(configFixture);
        if (url === `/api/v1/autopilot/tasks/${autopilotTaskID}`) return pendingTask ?? Response.json(autopilotFixture());
        if (url.includes("/stream?")) return new Promise<Response>((_resolve, reject) => init?.signal?.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")), { once: true }));
        return Response.json([]);
    });
    vi.stubGlobal("fetch", fetcher);
    window.history.replaceState({ idx: 0 }, "", path);
    router = createBrowserRouter([{ element: <Layout />, children: [
        { path: "/autopilot/:id", element: <AutopilotTaskPage /> },
        { path: "/config", element: <ConfigPage /> },
    ] }], { basename: "/ui" });
    const client = createTestQueryClient();
    render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>);
    return { client, fetcher };
}

it("blocks Back to a real task section and keeps the draft until departure is confirmed", async () => {
    const { fetcher } = show();
    fireEvent.click(await screen.findByRole("link", { name: "Inputs & scope" }));
    await waitFor(() => expect(router!.state.location.hash).toBe("#task-scope"));
    expect(window.history.state.idx).toBe(1);
    fireEvent.click(screen.getByRole("link", { name: "Settings" }));
    fireEvent.change(await screen.findByLabelText("LLM model"), { target: { value: "unsaved-back-draft" } });
    await act(async () => { window.history.back(); });
    const stay = await screen.findByRole("button", { name: "Stay" });
    await waitFor(() => expect(window.location.pathname).toBe("/ui/config"));
    fireEvent.click(stay);
    expect(screen.getByLabelText("LLM model")).toHaveValue("unsaved-back-draft");
    await act(async () => { window.history.back(); });
    const leave = await screen.findByRole("button", { name: "Leave without saving" });
    await waitFor(() => expect(window.location.pathname).toBe("/ui/config"));
    fireEvent.click(leave);
    await waitFor(() => expect(window.location.pathname).toBe(`/ui/autopilot/${autopilotTaskID}`));
    expect(router!.state.location.hash).toBe("#task-scope");
    expect(screen.queryByLabelText("LLM model")).toBeNull();
    expect(fetcher.mock.calls.every(([, init]) => init?.method !== "PUT")).toBe(true);
});

it("preserves query parameters and does not scroll again on background task updates", async () => {
    const { client } = show(`/ui/autopilot/${autopilotTaskID}?audit=kept`);
    const link = await screen.findByRole("link", { name: "Inputs & scope" });
    const scroll = vi.fn(); document.getElementById("task-scope")!.scrollIntoView = scroll;
    fireEvent.click(link);
    await waitFor(() => expect(scroll).toHaveBeenCalledOnce());
    expect(router!.state.location.search).toBe("?audit=kept");
    act(() => { client.setQueryData(["autopilot", "snapshot", autopilotTaskID], autopilotFixture(4)); });
    await screen.findByText(/Revision 4/);
    expect(scroll).toHaveBeenCalledOnce();
});

it("also protects a dirty settings form when using browser Forward", async () => {
    show("/ui/config");
    await screen.findByLabelText("LLM model");
    await act(async () => { await router!.navigate(`/autopilot/${autopilotTaskID}`); });
    await screen.findByRole("link", { name: "Inputs & scope" });
    await act(async () => { window.history.back(); });
    fireEvent.change(await screen.findByLabelText("LLM model"), { target: { value: "forward-draft" } });
    await act(async () => { window.history.forward(); });
    const stay = await screen.findByRole("button", { name: "Stay" });
    await waitFor(() => expect(window.location.pathname).toBe("/ui/config"));
    fireEvent.click(stay);
    expect(screen.getByLabelText("LLM model")).toHaveValue("forward-draft");
});

it("scrolls to a deep-linked section only after its task data appears", async () => {
    let finish!: (value: Response) => void;
    const pending = new Promise<Response>(resolve => { finish = resolve; });
    const previous = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollIntoView");
    const targets: string[] = [];
    Object.defineProperty(HTMLElement.prototype, "scrollIntoView", { configurable: true, value: function (this: HTMLElement) { targets.push(this.id); } });
    try {
        show(`/ui/autopilot/${autopilotTaskID}#task-scope`, pending);
        await screen.findByText("Loading task…");
        expect(targets).toEqual([]);
        await act(async () => { finish(Response.json(autopilotFixture())); });
        await screen.findByRole("link", { name: "Inputs & scope" });
        expect(targets).toEqual(["task-scope"]);
    } finally {
        if (previous) Object.defineProperty(HTMLElement.prototype, "scrollIntoView", previous);
        else delete (HTMLElement.prototype as Partial<HTMLElement>).scrollIntoView;
    }
});

it("keeps a changed settings draft across real section links and focuses Skip to content", async () => {
    show("/ui/config?audit=kept");
    fireEvent.change(await screen.findByLabelText("LLM model"), { target: { value: "same-form-draft" } });
    const scroll = vi.fn(); document.getElementById("settings-models")!.scrollIntoView = scroll;
    fireEvent.click(screen.getByRole("link", { name: /^Models/ }));
    await waitFor(() => expect(scroll).toHaveBeenCalledOnce());
    expect(router!.state.location.search).toBe("?audit=kept");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.getByLabelText("LLM model")).toHaveValue("same-form-draft");
    fireEvent.click(screen.getByRole("link", { name: "Skip to content" }));
    await waitFor(() => expect(document.getElementById("main-content")).toHaveFocus());
    expect(router!.state.location.hash).toBe("#main-content");
    expect(window.history.state.idx).toBe(2);
    expect(screen.queryByRole("dialog")).toBeNull();
});

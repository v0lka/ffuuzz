import { afterEach, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, Link, RouterProvider } from "react-router-dom";
import ConfigPage from "@/pages/ConfigPage";
import { configFixture, runtimeSettingsFixture } from "@/test/config-fixtures";
import { createTestQueryClient } from "@/test/test-utils";

afterEach(() => { vi.unstubAllGlobals(); });
function show() {
    let stored = structuredClone(configFixture);
    const fetcher = vi.fn(async (url: string, init?: RequestInit) => {
        if (url.endsWith("/runtime")) return Response.json(runtimeSettingsFixture);
        if (init?.method === "PUT") {
            const patch = JSON.parse(String(init.body));
            stored = { ...stored, ...patch, revision: "saved-next", llm: { ...stored.llm, ...patch.llm } };
            return Response.json({ message: "Saved" });
        }
        return Response.json(stored);
    });
    vi.stubGlobal("fetch", fetcher);
    const router = createMemoryRouter([
        { path: "/config", element: <><Link to="/campaigns">Campaign list</Link><Link to="/config#settings-models">Model section</Link><ConfigPage /></> },
        { path: "/campaigns", element: <h1>Campaign destination</h1> },
    ], { initialEntries: ["/campaigns", "/config"] });
    render(<QueryClientProvider client={createTestQueryClient()}><RouterProvider router={router} /></QueryClientProvider>);
    return { router, fetcher };
}

it("keeps a dirty draft when departure is cancelled and discards it only after confirmation", async () => {
    const { fetcher } = show();
    fireEvent.change(await screen.findByLabelText("LLM model"), { target: { value: "unsaved-model" } });
    fireEvent.click(screen.getByRole("link", { name: "Campaign list" }));
    const dialog = await screen.findByRole("dialog", { name: "Leave this form?" });
    expect(dialog).toBeVisible();
    expect(screen.getByRole("button", { name: "Stay" })).toHaveFocus();
    fireEvent.click(screen.getByRole("button", { name: "Stay" }));
    expect(screen.getByLabelText("LLM model")).toHaveValue("unsaved-model");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("link", { name: "Campaign list" }));
    fireEvent.click(await screen.findByRole("button", { name: "Leave without saving" }));
    expect(await screen.findByRole("heading", { name: "Campaign destination" })).toBeVisible();
    expect(fetcher.mock.calls.every(([, init]) => init?.method !== "PUT")).toBe(true);
    expect(localStorage.length).toBe(0); expect(sessionStorage.length).toBe(0);
});

it("allows section links, warns on browser Back and refresh, and stops warning after reverting", async () => {
    const { router } = show();
    const field = await screen.findByLabelText("LLM model");
    const clean = new Event("beforeunload", { cancelable: true }); window.dispatchEvent(clean);
    expect(clean.defaultPrevented).toBe(false);
    fireEvent.change(field, { target: { value: "another-model" } });
    fireEvent.click(screen.getByRole("link", { name: "Model section" }));
    await waitFor(() => expect(router.state.location.hash).toBe("#settings-models"));
    expect(screen.queryByRole("dialog")).toBeNull();
    const dirty = new Event("beforeunload", { cancelable: true }); window.dispatchEvent(dirty);
    expect(dirty.defaultPrevented).toBe(true);
    await act(async () => { await router.navigate(-2); });
    fireEvent.click(await screen.findByRole("button", { name: "Stay" }));
    fireEvent.change(field, { target: { value: configFixture.llm.model } });
    const reverted = new Event("beforeunload", { cancelable: true }); window.dispatchEvent(reverted);
    expect(reverted.defaultPrevented).toBe(false);
    fireEvent.click(screen.getByRole("link", { name: "Campaign list" }));
    expect(await screen.findByRole("heading", { name: "Campaign destination" })).toBeVisible();
});

it("permits departure after an acknowledged save and fresh revision read", async () => {
    show();
    fireEvent.change(await screen.findByLabelText("LLM model"), { target: { value: "saved-model" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Configuration" }));
    await screen.findByText("Configuration saved. Changes take effect on next restart.");
    fireEvent.click(screen.getByRole("link", { name: "Campaign list" }));
    expect(await screen.findByRole("heading", { name: "Campaign destination" })).toBeVisible();
    expect(screen.queryByRole("dialog")).toBeNull();
});

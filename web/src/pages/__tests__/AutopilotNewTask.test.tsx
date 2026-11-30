import { afterEach, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, Link, RouterProvider } from "react-router-dom";
import AutopilotPage from "../AutopilotPage";
import { createTestQueryClient } from "@/test/test-utils";
import { runtimeSettingsFixture } from "@/test/config-fixtures";
import { autopilotReceipt, autopilotReply, autopilotTaskID } from "@/test/autopilot-fixtures";

afterEach(() => { vi.unstubAllGlobals(); });
function show() {
    let created = 0;
    const fetcher = vi.fn(async (url: string, init?: RequestInit) => {
        if (init?.method === "POST") {
            const receipt = autopilotReceipt("create");
            created++;
            if (created > 1) receipt.receipt!.task_id = "99999999-9999-4999-8999-999999999999";
            return autopilotReply(receipt, 201);
        }
        if (url.endsWith("/runtime")) return autopilotReply({ ...runtimeSettingsFixture, fields: { ...runtimeSettingsFixture.fields, autopilot_enabled: { effective: "true", source: "default" } } });
        if (url.endsWith("/backends")) return autopilotReply({ backends: [{ id: "default", provider: "openai", model: "fixture-model", enabled: true }] });
        return autopilotReply([]);
    });
    vi.stubGlobal("fetch", fetcher);
    const router = createMemoryRouter([
        { path: "/autopilot", element: <AutopilotPage /> },
        { path: "/autopilot/:id", element: <Link to="/autopilot">Back to new task</Link> },
        { path: "/config", element: <h1>Model setup destination</h1> },
    ], { initialEntries: ["/autopilot"] });
    render(<QueryClientProvider client={createTestQueryClient()}><RouterProvider router={router} /></QueryClientProvider>);
    return { router, fetcher };
}

it("creates a second identical task only after the explicit new-task action, without a false departure warning", async () => {
    const { fetcher, router } = show();
    fireEvent.change(await screen.findByLabelText("Task goal"), { target: { value: "Same task goal" } });
    fireEvent.click(screen.getByRole("button", { name: "Create task" }));
    const back = await screen.findByRole("link", { name: "Back to new task" });
    expect(router.state.location.pathname).toBe(`/autopilot/${autopilotTaskID}`);
    fireEvent.click(back);
    const another = await screen.findByRole("button", { name: "Create another task" });
    expect(screen.queryByRole("button", { name: "Create task" })).toBeNull();
    fireEvent.click(another);
    expect(await screen.findByLabelText("Task goal")).toHaveValue("");
    fireEvent.change(screen.getByLabelText("Task goal"), { target: { value: "Same task goal" } });
    fireEvent.click(screen.getByRole("button", { name: "Create task" }));
    await screen.findByRole("link", { name: "Back to new task" });
    expect(router.state.location.pathname).toBe("/autopilot/99999999-9999-4999-8999-999999999999");
    expect(screen.queryByRole("dialog")).toBeNull();
    const posts = fetcher.mock.calls.filter(([, init]) => init?.method === "POST");
    expect(posts).toHaveLength(2);
    expect(posts[1]![1]!.body).toBe(posts[0]![1]!.body);
    expect(new Headers(posts[1]![1]!.headers).get("Idempotency-Key")).not.toBe(new Headers(posts[0]![1]!.headers).get("Idempotency-Key"));
});

it("warns before leaving an unsent task draft for model setup and retains it on cancel", async () => {
    const { router, fetcher } = show();
    fireEvent.change(await screen.findByLabelText("Task goal"), { target: { value: "Unsent task draft" } });
    fireEvent.click(screen.getByRole("link", { name: "Set up AI connection" }));
    fireEvent.click(await screen.findByRole("button", { name: "Stay" }));
    expect(screen.getByLabelText("Task goal")).toHaveValue("Unsent task draft");
    expect(router.state.location.pathname).toBe("/autopilot");
    expect(fetcher.mock.calls.filter(([, init]) => init?.method === "POST")).toHaveLength(0);
    await act(async () => { await router.navigate("/config"); });
    fireEvent.click(await screen.findByRole("button", { name: "Leave without saving" }));
    expect(await screen.findByRole("heading", { name: "Model setup destination" })).toBeVisible();
});

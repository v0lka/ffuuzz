import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { createTestQueryClient } from "@/test/test-utils";
import AutopilotTaskPage from "@/pages/AutopilotTaskPage";
import { autopilotFixture, autopilotRecordingID, autopilotReportID, autopilotTaskID, autopilotTimestamp } from "@/test/autopilot-fixtures";
import { recordingFixture } from "@/test/api-fixtures";
import { runtimeSettingsFixture } from "@/test/config-fixtures";
import type { AutopilotSnapshot } from "@/types/autopilot";

const fetcher = vi.fn();
let snapshot: AutopilotSnapshot;
beforeEach(() => {
    snapshot = autopilotFixture();
    fetcher.mockReset().mockImplementation(async (url: string, init: RequestInit = {}) => {
        if (init.method === "POST") throw new Error("Presentation must not start work");
        if (url === "/api/v1/config/runtime") return Response.json({ ...runtimeSettingsFixture, fields: { ...runtimeSettingsFixture.fields, autopilot_enabled: { effective: "true", source: "default" } } });
        if (url.includes("/stream?")) return new Promise<Response>((_resolve, reject) => init.signal?.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")), { once: true }));
        if (url === `/api/v1/autopilot/tasks/${autopilotTaskID}`) return Response.json(snapshot);
        if (url.startsWith("/api/v1/recordings?")) return Response.json([{ ...recordingFixture, id: autopilotRecordingID }]);
        return Response.json({ error: "UNAVAILABLE", message: "Saved result unavailable", request_id: "fixture" }, { status: 503 });
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => { cleanup(); vi.unstubAllGlobals(); vi.restoreAllMocks(); });

function show() {
    const client = createTestQueryClient();
    render(<QueryClientProvider client={client}><MemoryRouter basename="/ui" initialEntries={[`/ui/autopilot/${autopilotTaskID}`]}><Routes><Route path="/autopilot/:id" element={<AutopilotTaskPage />} /></Routes></MemoryRouter></QueryClientProvider>);
    return client;
}
const sectionIDs = () => Array.from(document.querySelectorAll(".ff-anchor-section")).map(node => node.id);

it("shows the saved plan scope and limits next to approval without starting work", async () => {
    show();
    const approval = await screen.findByRole("region", { name: "Plan approval summary" });
    expect(approval).toHaveTextContent("Saved plan 1");
    expect(approval).toHaveTextContent("https://fixture.invalid");
    expect(approval).toHaveTextContent("GET · allowed paths: / · excluded paths: none");
    expect(approval).toHaveTextContent("Fuzzing: not allowed · reproduction: not allowed · redirects: none");
    expect(approval).toHaveTextContent(snapshot.task.constraints_ref);
    expect(approval).toHaveTextContent("Unsaved scope edits below are not included");
    expect(within(approval).getByRole("link")).toHaveAttribute("href", `/ui/autopilot/${autopilotTaskID}#task-scope`);
    expect(sectionIDs().slice(0, 2)).toEqual(["task-workspace", "task-scope"]);
    expect(screen.getAllByRole("button", { name: "Start approved plan 1" })).toHaveLength(1);
    expect(fetcher.mock.calls.every(([, init]) => (!init?.method || init.method === "GET"))).toBe(true);
});

it("preserves the same conversation and scope draft nodes while stage changes reorder sections", async () => {
    const client = show();
    const chat = await screen.findByRole("textbox", { name: "Message Planner" });
    const scope = await screen.findByLabelText("Target 1 allowed paths");
    fireEvent.change(chat, { target: { value: "Keep this conversation draft" } });
    fireEvent.change(scope, { target: { value: "/draft-only/\n" } });
    const running = structuredClone(snapshot);
    running.task.state = "running";
    running.task.started_at = autopilotTimestamp;
    running.task.revision = 4;
    running.watermark = 4;
    act(() => client.setQueryData(["autopilot", "snapshot", autopilotTaskID], running));
    await screen.findByText(/Revision 4/);
    expect(sectionIDs()[0]).toBe("task-team");
    expect(screen.getByRole("textbox", { name: "Message Planner" })).toBe(chat);
    expect(chat).toHaveValue("Keep this conversation draft");
    expect(screen.getByLabelText("Target 1 allowed paths")).toBe(scope);
    expect(scope).toHaveValue("/draft-only/\n");
    expect(scope).toBeDisabled();
    expect(screen.queryByRole("region", { name: "Plan approval summary" })).toBeNull();

    const finished = structuredClone(running);
    finished.task.state = "completed";
    finished.task.report_ref = autopilotReportID;
    finished.task.revision = 5;
    finished.watermark = 5;
    act(() => client.setQueryData(["autopilot", "snapshot", autopilotTaskID], finished));
    await screen.findByText(/Revision 5/);
    expect(sectionIDs()[0]).toBe("task-results");
    expect(screen.getByRole("textbox", { name: "Message Planner" })).toBe(chat);
    expect(chat).toHaveValue("Keep this conversation draft");
    expect(screen.getByLabelText("Target 1 allowed paths")).toBe(scope);
    expect(scope).toHaveValue("/draft-only/\n");
    expect(fetcher.mock.calls.every(([, init]) => (!init?.method || init.method === "GET"))).toBe(true);
});

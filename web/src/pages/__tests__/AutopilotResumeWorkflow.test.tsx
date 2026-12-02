import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Route, Routes } from "react-router-dom";
import { fireEvent, render, screen, waitFor, within } from "@/test/test-utils";
import AutopilotTaskPage from "@/pages/AutopilotTaskPage";
import { autopilotFixture, autopilotReceipt, autopilotReply, autopilotTaskID } from "@/test/autopilot-fixtures";
import { pausedAutopilotFixture, resumeReceipt } from "@/test/autopilot-resume-fixtures";
import { runtimeSettingsFixture } from "@/test/config-fixtures";
import type { AutopilotSnapshot } from "@/types/autopilot";

const fetcher = vi.fn();
let snapshot: AutopilotSnapshot;
let write: (url: string, init: RequestInit) => Promise<Response>;
const posts = () => fetcher.mock.calls.filter(([, init]) => init?.method === "POST");
function show() { return render(<Routes><Route path="/autopilot/:id" element={<AutopilotTaskPage />} /></Routes>, { initialEntries: [`/ui/autopilot/${autopilotTaskID}`] }); }
beforeEach(() => {
    snapshot = pausedAutopilotFixture();
    write = async () => autopilotReply(resumeReceipt(), 202);
    fetcher.mockReset().mockImplementation(async (url: string, init: RequestInit = {}) => {
        if (init.method === "POST") return write(url, init);
        if (url === "/api/v1/config/runtime") return autopilotReply({ ...runtimeSettingsFixture, fields: { autopilot_enabled: { effective: "true", source: "flag" } } });
        if (url.includes("/stream?")) return new Promise<Response>((_resolve, reject) => init.signal?.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")), { once: true }));
        if (url === `/api/v1/autopilot/tasks/${autopilotTaskID}`) return autopilotReply(snapshot);
        throw new Error(`Unexpected fixture request ${url}`);
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());
async function refresh() {
    await waitFor(() => expect(screen.getByRole("button", { name: "Refresh saved state" })).toBeEnabled());
    const before = fetcher.mock.calls.filter(([url]) => url === `/api/v1/autopilot/tasks/${autopilotTaskID}`).length;
    fireEvent.click(screen.getByRole("button", { name: "Refresh saved state" }));
    await waitFor(() => expect(fetcher.mock.calls.filter(([url]) => url === `/api/v1/autopilot/tasks/${autopilotTaskID}`).length).toBeGreaterThan(before));
}

describe("Autopilot explicit execution recovery", () => {
    it("shows a pause and restores from a fresh page without a local Start identity", async () => {
        snapshot.execution!.failure!.message = "PRIVATE_BACKEND_FAILURE";
        show(); const button = await screen.findByRole("button", { name: "Restore execution" });
        expect(button).toBeEnabled(); expect(screen.queryByText("Task in progress")).not.toBeInTheDocument();
        expect(screen.getByLabelText("Execution paused").querySelector("svg")).not.toHaveClass("motion-safe:animate-pulse");
        expect(document.body).not.toHaveTextContent("PRIVATE_BACKEND_FAILURE"); expect(posts()).toHaveLength(0);
        fireEvent.click(button); fireEvent.click(button);
        await screen.findByText(/Recovery accepted/);
        expect(posts()).toHaveLength(1); expect(posts()[0]![0]).toBe(`/api/v1/autopilot/tasks/${autopilotTaskID}/resume`);
        expect(JSON.parse(posts()[0]![1].body)).toMatchObject({ instance_id: snapshot.execution!.instance_id, execution_revision: 1, start_ref: snapshot.execution!.recovery!.start_ref, expected_revision: 4 });
        expect(new Headers(posts()[0]![1].headers).has("Idempotency-Key")).toBe(false);
        expect(button).toBeDisabled(); expect(screen.getByRole("button", { name: "Stop task" })).toBeEnabled();
        expect(within(screen.getByRole("region", { name: "Task controls" })).getByText("running")).toBeInTheDocument();
        expect(localStorage.length).toBe(0); expect(sessionStorage.length).toBe(0);
    });
    it("waits after acceptance and permits a fresh explicit recovery after the next failure", async () => {
        show(); fireEvent.click(await screen.findByRole("button", { name: "Restore execution" }));
        await screen.findByText(/Recovery accepted/); await refresh(); expect(posts()).toHaveLength(1);
        snapshot = pausedAutopilotFixture(2); await refresh();
        await waitFor(() => expect(screen.getByRole("button", { name: "Restore execution" })).toBeEnabled());
        expect(posts()).toHaveLength(1); fireEvent.click(screen.getByRole("button", { name: "Restore execution" }));
        await waitFor(() => expect(posts()).toHaveLength(2)); expect(JSON.parse(posts()[1]![1].body).execution_revision).toBe(2);
    });
    it("retains an uncertain recovery through refresh and retries only its frozen checkpoint", async () => {
        write = async () => autopilotReply({ error: "OUTCOME_UNKNOWN", message: "PRIVATE_ERROR", request_id: "fixture" }, 503);
        show(); fireEvent.click(await screen.findByRole("button", { name: "Restore execution" }));
        await screen.findByRole("button", { name: "Retry same recovery" });
        const original = posts()[0]![1].body;
        snapshot = pausedAutopilotFixture(2); await refresh(); expect(posts()).toHaveLength(1);
        expect(screen.getByRole("button", { name: "Restore execution" })).toBeDisabled();
        write = async () => autopilotReply(resumeReceipt(), 202);
        fireEvent.click(screen.getByRole("button", { name: "Retry same recovery" }));
        await waitFor(() => expect(posts()).toHaveLength(2)); expect(posts()[1]![1].body).toBe(original);
        expect(document.body).not.toHaveTextContent("PRIVATE_ERROR");
    });
    it("observes restored execution and never revives a late pause at the same task revision", async () => {
        show(); fireEvent.click(await screen.findByRole("button", { name: "Restore execution" }));
        await screen.findByText(/Recovery accepted/);
        const late = snapshot;
        snapshot = { ...snapshot, execution: { ...snapshot.execution!, revision: 2, state: "running", recovery: undefined, failure: undefined } };
        await refresh(); await screen.findByText("Task in progress");
        expect(screen.queryByRole("button", { name: "Restore execution" })).not.toBeInTheDocument();
        snapshot = late; await refresh();
        expect(screen.getByText("Task in progress")).toBeInTheDocument();
        expect(screen.queryByRole("button", { name: "Restore execution" })).not.toBeInTheDocument(); expect(posts()).toHaveLength(1);
    });
    it("keeps recovery revoked when an older paused snapshot arrives", async () => {
        show();
        expect(await screen.findByRole("button", { name: "Restore execution" })).toBeEnabled();
        const late = snapshot;
        snapshot = { ...snapshot, execution: { ...snapshot.execution!, revision: 2, recovery: undefined } };
        await refresh();
        await screen.findByText(/Recovery is not available for this saved state/);
        expect(screen.queryByRole("button", { name: "Restore execution" })).not.toBeInTheDocument();

        snapshot = late;
        await refresh();
        await waitFor(() => expect(screen.getByRole("button", { name: "Refresh saved state" })).toBeEnabled());
        expect(screen.getByText(/Recovery is not available for this saved state/)).toBeInTheDocument();
        expect(screen.queryByRole("button", { name: "Restore execution" })).not.toBeInTheDocument();
        expect(posts()).toHaveLength(0);
    });
    it.each(["waiting_user", "stopping", "completed", "partial", "failed", "cancelled", "interrupted"] as const)("does not offer recovery while %s", async state => {
        snapshot.task.state = state; show(); await screen.findByRole("region", { name: "Task controls" });
        expect(screen.queryByRole("button", { name: "Restore execution" })).not.toBeInTheDocument(); expect(posts()).toHaveLength(0);
    });
    it("keeps Stop authoritative even before a fresh snapshot arrives", async () => {
        show(); await screen.findByRole("button", { name: "Restore execution" });
        fireEvent.click(screen.getByRole("button", { name: "Stop task" })); await screen.findByText(/Stop accepted/);
        expect(screen.getByRole("button", { name: "Restore execution" })).toBeDisabled(); expect(posts()).toHaveLength(1);
    });
    it("blocks recovery while Stop acceptance is unknown", async () => {
        write = async () => { throw new TypeError("Dropped stop response"); };
        show(); await screen.findByRole("button", { name: "Restore execution" });
        fireEvent.click(screen.getByRole("button", { name: "Stop task" })); await screen.findByRole("button", { name: "Retry same stop attempt" });
        expect(screen.getByRole("button", { name: "Restore execution" })).toBeDisabled(); expect(posts()).toHaveLength(1);
    });
    it("keeps unknown Start acceptance separate from recovery of an observed checkpoint", async () => {
        snapshot = autopilotFixture(); write = async () => { throw new TypeError("Dropped acknowledgement"); };
        show(); fireEvent.click(await screen.findByRole("button", { name: "Start approved plan 1" }));
        await screen.findByRole("button", { name: "Retry same start attempt" });
        snapshot = pausedAutopilotFixture(); await refresh();
        await waitFor(() => expect(screen.getByRole("button", { name: "Restore execution" })).toBeDisabled());
        expect(posts()).toHaveLength(1);
    });
    it.each(["legacy", "no checkpoint"])("does not invent recovery for %s metadata", async mode => {
        if (mode === "legacy") snapshot.execution = undefined;
        else snapshot.execution!.recovery = undefined;
        show(); await screen.findByRole("region", { name: "Task controls" }); await refresh();
        expect(screen.queryByRole("button", { name: "Restore execution" })).not.toBeInTheDocument(); expect(posts()).toHaveLength(0);
    });
});

function stoppedSnapshot(): AutopilotSnapshot {
    const base = pausedAutopilotFixture(2);
    return { ...base, task: { ...base.task, state: "stopping" }, stop_requested: true,
        execution: { ...base.execution!, phase: "report", recovery: undefined,
            failure: { code: "STORAGE_UNAVAILABLE", message: "PRIVATE_REPORT_FAILURE" } } };
}

const stopKey = (index: number) => new Headers(posts()[index]![1].headers).get("Idempotency-Key");

describe("Autopilot Stop finalization", () => {
    it("redelivers an accepted Stop instead of returning the cached receipt", async () => {
        write = async () => {
            const stopped = stoppedSnapshot();
            snapshot = posts().length === 1 ? stopped : { ...stopped, task: { ...stopped.task, state: "cancelled", revision: 5 }, watermark: 5 };
            return autopilotReply(autopilotReceipt("task_stopped"), 202);
        };
        show();
        fireEvent.click(await screen.findByRole("button", { name: "Stop task" }));
        const finish = await screen.findByRole("button", { name: "Finish stopping" });
        expect(screen.getByRole("button", { name: "Stop task" })).toBeDisabled();
        expect(screen.queryByRole("button", { name: "Restore execution" })).not.toBeInTheDocument();
        expect(screen.getByText(/Saved task data is temporarily unavailable/)).toBeInTheDocument();
        expect(document.body).not.toHaveTextContent("PRIVATE_REPORT_FAILURE");
        await refresh(); expect(posts()).toHaveLength(1);
        fireEvent.click(finish); fireEvent.click(finish);
        await screen.findByText("cancelled");
        expect(screen.queryByRole("button", { name: "Finish stopping" })).not.toBeInTheDocument();
        expect(posts()).toHaveLength(2);
        expect(posts()[1]![0]).toBe(`/api/v1/autopilot/tasks/${autopilotTaskID}/stop`);
        expect(stopKey(1)).toBe(stopKey(0));
        expect(posts()[1]![1].body).toBeUndefined();
    });

    it("reuses the same fallback key after reloading while finalization is still pending", async () => {
        snapshot = { ...stoppedSnapshot(), execution: undefined };
        write = async () => autopilotReply(autopilotReceipt("task_stopped"), 202);
        const first = show();
        const finish = await screen.findByRole("button", { name: "Finish stopping" });
        await refresh(); expect(posts()).toHaveLength(0);
        fireEvent.click(finish);
        await screen.findByText(/Stop accepted\./);
        expect(stopKey(0)).toBe("11111111-1111-8111-8111-111111111111");
        first.unmount();
        show();
        const afterReload = await screen.findByRole("button", { name: "Finish stopping" });
        expect(posts()).toHaveLength(1);
        fireEvent.click(afterReload);
        await screen.findByText(/Stop accepted\./);
        expect(posts()).toHaveLength(2); expect(stopKey(1)).toBe(stopKey(0));
        expect(localStorage.length).toBe(0); expect(sessionStorage.length).toBe(0);
    });

    it.each(["active", "terminal", "without Stop"])("does not offer finalization for %s", async mode => {
        snapshot = stoppedSnapshot();
        if (mode === "active") snapshot.execution = { ...snapshot.execution!, state: "running", failure: undefined };
        else if (mode === "terminal") snapshot.task.state = "cancelled";
        else snapshot.stop_requested = false;
        show(); await screen.findByRole("region", { name: "Task controls" });
        expect(screen.queryByRole("button", { name: "Finish stopping" })).not.toBeInTheDocument();
        expect(posts()).toHaveLength(0);
    });

    it("keeps an unknown Stop on its existing retry path", async () => {
        write = async () => { throw new TypeError("Dropped Stop response"); };
        show(); fireEvent.click(await screen.findByRole("button", { name: "Stop task" }));
        const retry = await screen.findByRole("button", { name: "Retry same stop attempt" });
        snapshot = stoppedSnapshot(); await refresh();
        expect(await screen.findByRole("button", { name: "Finish stopping" })).toBeDisabled();
        expect(posts()).toHaveLength(1);
        write = async () => autopilotReply(autopilotReceipt("task_stopped"), 202);
        fireEvent.click(retry);
        await screen.findByText(/Stop accepted\./);
        expect(posts()).toHaveLength(2); expect(stopKey(1)).toBe(stopKey(0));
    });
});

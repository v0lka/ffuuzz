import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Route, Routes } from "react-router-dom";
import { onlineManager } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@/test/test-utils";
import { setAPIToken } from "@/api/access";
import AutopilotPage from "@/pages/AutopilotPage";
import AutopilotTaskPage from "@/pages/AutopilotTaskPage";
import { recordingFixture } from "@/test/api-fixtures";
import { autopilotAttemptID, autopilotFixture, autopilotQuestionID, autopilotReceipt, autopilotRecordingID, autopilotReply, autopilotReportID, autopilotTaskID, autopilotTimestamp } from "@/test/autopilot-fixtures";
import type { AutopilotSnapshot } from "@/types/autopilot";
import { runtimeSettingsFixture } from "@/test/config-fixtures";
const fetcher = vi.fn();
let snapshot: AutopilotSnapshot;
let write: (url: string, init: RequestInit) => Promise<Response>;
const posts = () => fetcher.mock.calls.filter(([, init]) => init?.method === "POST");
function show(path = `/ui/autopilot/${autopilotTaskID}`) {
    return render(<Routes><Route path="/autopilot" element={<AutopilotPage />} /><Route path="/autopilot/:id" element={<AutopilotTaskPage />} /></Routes>, { initialEntries: [path] });
}
beforeEach(() => {
    onlineManager.setOnline(true);
    snapshot = autopilotFixture();
    write = async url => autopilotReply(autopilotReceipt(url.split("/").slice(-1)[0]), url === "/api/v1/autopilot/tasks" ? 201 : 202);
    fetcher.mockReset().mockImplementation(async (url: string, init: RequestInit = {}) => {
        if (init.method === "POST") return write(url, init);
        if (url === "/api/v1/config/runtime") return autopilotReply({ ...runtimeSettingsFixture, fields: { ...runtimeSettingsFixture.fields, autopilot_enabled: { effective: "true", source: "default" } } });
        if (url.includes("/stream?")) return new Promise<Response>((_resolve, reject) => init.signal?.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")), { once: true }));
        if (url === `/api/v1/autopilot/tasks/${autopilotTaskID}`) return autopilotReply(snapshot);
        if (url.startsWith("/api/v1/autopilot/tasks?")) return autopilotReply([]);
        if (url.startsWith("/api/v1/recordings?")) return autopilotReply([{ ...recordingFixture, id: autopilotRecordingID }]);
        if (url === "/api/v1/llm/backends") return autopilotReply({ backends: [{ id: "default", provider: "openai", model: "fixture-model", enabled: true }] });
        throw new Error(`Unexpected request ${url}`);
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => { setAPIToken(""); onlineManager.setOnline(true); vi.unstubAllGlobals(); vi.restoreAllMocks(); });
describe("Autopilot workspace", () => {
    it("offers model setup on a clean profile while preserving draft creation", async () => {
        const original = fetcher.getMockImplementation()!;
        fetcher.mockImplementation((url: string, init: RequestInit = {}) => url === "/api/v1/llm/backends"
            ? Promise.resolve(autopilotReply({ backends: [{ id: "default", provider: "openai", model: "fixture-model", enabled: false }] }))
            : original(url, init));
        show("/ui/autopilot");
        expect(await screen.findByText(/Enable a model to prepare a plan/)).toBeVisible();
        expect(screen.getByRole("link", { name: "Set up AI connection" })).toHaveAttribute("href", "/ui/config#settings-models");
        expect(posts()).toHaveLength(0);
        fireEvent.change(screen.getByRole("textbox", { name: "Task goal" }), { target: { value: "Inspect a saved recording" } });
        fireEvent.click(screen.getByRole("button", { name: "Create task" }));
        expect(await screen.findByRole("region", { name: "Task controls" })).toBeVisible();
        expect(posts()).toHaveLength(1);
    });

    it.each(["/ui/autopilot", `/ui/autopilot/${autopilotTaskID}`])("keeps %s read-only while the startup setting is disabled", async path => {
        const original = fetcher.getMockImplementation()!;
        fetcher.mockImplementation((url: string, init: RequestInit = {}) => url === "/api/v1/config/runtime" ? Promise.resolve(autopilotReply({ ...runtimeSettingsFixture, fields: { autopilot_enabled: { effective: "false", source: "flag" } } })) : original(url, init));
        show(path);
        await screen.findByRole("heading", { name: "Autopilot is turned off" });
        expect(screen.getByText("FFUUZZ_AUTOPILOT_ENABLED=true")).toBeVisible();
        expect(screen.getByRole("link", { name: "View running configuration" })).toHaveAttribute("href", "/ui/config");
        expect(fetcher.mock.calls.every(([url]) => url === "/api/v1/config/runtime")).toBe(true);
        expect(posts()).toHaveLength(0);
        expect(screen.queryByRole("button", { name: "Start approved plan 1" })).not.toBeInTheDocument();
    });
    it("requires an affirmative startup field before mounting task observers", async () => {
        fetcher.mockResolvedValue(autopilotReply(runtimeSettingsFixture));
        show();
        await screen.findByRole("region", { name: "Autopilot disabled" });
        expect(fetcher.mock.calls.every(([url]) => url === "/api/v1/config/runtime")).toBe(true);
    });
    it("lets a failed availability check be retried without dispatching a task", async () => {
        const original = fetcher.getMockImplementation()!;
        fetcher.mockImplementation((url: string, init: RequestInit = {}) => url === "/api/v1/config/runtime" ? Promise.resolve(autopilotReply({ error: "UNAVAILABLE", message: "runtime unavailable", request_id: "fixture" }, 503)) : original(url, init));
        show();
        fireEvent.click(await screen.findByRole("button", { name: "Retry availability" }));
        await waitFor(() => expect(fetcher.mock.calls).toHaveLength(2));
        expect(fetcher.mock.calls.every(([url]) => url === "/api/v1/config/runtime")).toBe(true);
        expect(posts()).toHaveLength(0);
    });
    it("keeps Stop independent while Start is waiting for its receipt", async () => {
        write = async url => url.endsWith("/start") ? new Promise<Response>(() => {}) : autopilotReply(autopilotReceipt("stop"), 202);
        show();
        fireEvent.click(await screen.findByRole("button", { name: "Start approved plan 1" }));
        await screen.findByText("Waiting for the start receipt…");
        fireEvent.click(screen.getByRole("button", { name: "Stop task" }));
        await screen.findByText("Stop accepted. The task status below describes execution.");
        expect(posts().map(([url]) => url)).toEqual([`/api/v1/autopilot/tasks/${autopilotTaskID}/start`, `/api/v1/autopilot/tasks/${autopilotTaskID}/stop`]);
        expect(posts()[1]![1].body).toBeUndefined();
        const body = JSON.parse(posts()[0]![1].body); expect(body).toMatchObject({ expected_revision: 3, plan_version: 1, constraints_ref: snapshot.task.constraints_ref });
    });
    it("does not resubmit an accepted Start when a stale task read is still ready", async () => {
        show(); const start = await screen.findByRole("button", { name: "Start approved plan 1" });
        fireEvent.click(start); await screen.findByText("Start accepted. The task status below describes execution.");
        expect(start).toBeDisabled(); fireEvent.click(start);
        expect(posts()).toHaveLength(1);
        expect(screen.getByRole("region", { name: "Task controls" })).toHaveTextContent("ready");
    });
    it("retries unknown Start with the same frozen request and key, and never prints transport diagnostics", async () => {
        write = async () => { throw new TypeError("PRIVATE_TRANSPORT_MESSAGE"); };
        show(); fireEvent.click(await screen.findByRole("button", { name: "Start approved plan 1" }));
        const retry = await screen.findByRole("button", { name: "Retry same start attempt" });
        const original = posts()[0]![1];
        expect(screen.queryByText(/PRIVATE_TRANSPORT_MESSAGE/)).not.toBeInTheDocument();
        expect(screen.getByRole("button", { name: "Stop task" })).toBeEnabled();
        write = async () => autopilotReply(autopilotReceipt(), 202);
        fireEvent.click(retry); await screen.findByText("Start accepted. The task status below describes execution.");
        expect(posts()).toHaveLength(2); expect(posts()[1]![1].body).toBe(original.body);
        expect(new Headers(posts()[1]![1].headers).get("Idempotency-Key")).toBe(new Headers(original.headers).get("Idempotency-Key"));
    });
    it("shows five static roles and renders model replies and questions as inert text", async () => {
        const unsafe = "<img src=x onerror=alert(1)>";
        snapshot.messages = [{ id: autopilotQuestionID, kind: "question", text: unsafe, applied: false }];
        snapshot.turns = [{ id: "88888888-8888-4888-8888-888888888888", status: "completed", reply: unsafe, started_at: autopilotTimestamp, finished_at: autopilotTimestamp }];
        show(); const cards = await screen.findByRole("region", { name: "Autopilot roles" });
        for (const role of ["Planner", "Recon", "Fuzzer", "Triage", "Reporter"]) expect(within(cards).getByRole("article", { name: `${role} role` })).toBeInTheDocument();
        expect(screen.getAllByText(unsafe).length).toBeGreaterThanOrEqual(2);
        expect(document.querySelector("img[src=x]")).toBeNull();
        fireEvent.change(screen.getByRole("textbox", { name: `Answer question ${autopilotQuestionID}` }), { target: { value: "Use the selected inputs" } });
        fireEvent.click(screen.getByRole("button", { name: "Send answer" }));
        await screen.findByText("Answer accepted. The task status below describes execution.");
        expect(JSON.parse(posts()[0]![1].body)).toMatchObject({ question_id: autopilotQuestionID, text: "Use the selected inputs", expected_revision: 3 });
        expect(localStorage.length).toBe(0); expect(sessionStorage.length).toBe(0);
    });
    it("saves explicitly selected recordings and scope without credential values", async () => {
        snapshot.task.constraints_ref = ""; snapshot.scope = undefined; snapshot.task.state = "planning";
        show(); fireEvent.click(await screen.findByRole("checkbox", { name: `Use recording ${autopilotRecordingID}` }));
        fireEvent.change(screen.getByRole("textbox", { name: "Target 1 origin" }), { target: { value: "https://fixture.invalid" } });
        fireEvent.change(screen.getByRole("textbox", { name: "Target 1 allowed paths" }), { target: { value: "/api/\n/v2/\n" } });
        expect(screen.getByRole("textbox", { name: "Target 1 allowed paths" })).toHaveValue("/api/\n/v2/\n");
        fireEvent.click(screen.getByRole("checkbox", { name: "Allow Triage reproduction" }));
        fireEvent.click(screen.getByRole("button", { name: "Save inputs and scope" }));
        await screen.findByText("Configure accepted. The task status below describes execution.");
        expect(JSON.parse(posts()[0]![1].body)).toMatchObject({ expected_revision: 3, recording_ids: [autopilotRecordingID], scope: { targets: [{ origin: "https://fixture.invalid", allow_paths: ["/api/", "/v2/"] }], credentials: [], allow_fuzzing: false, allow_reproduction: true } });
    });
    it("creates a task, then opens its saved workspace without starting work", async () => {
        show("/ui/autopilot");
        fireEvent.change(await screen.findByRole("textbox", { name: "Task goal" }), { target: { value: "Check my fixture" } });
        expect(screen.getByRole("combobox", { name: "Planning mode" })).toHaveValue("");
        await screen.findByRole("option", { name: /fixture-model/ });
        fireEvent.click(screen.getByRole("button", { name: "Create task" }));
        await screen.findByRole("region", { name: "Task controls" });
        expect(posts()).toHaveLength(1); expect(posts()[0]![0]).toBe("/api/v1/autopilot/tasks");
        expect(JSON.parse(posts()[0]![1].body)).toMatchObject({ goal: "Check my fixture", backend_id: "default", limits: { model_calls: 40 } });
        expect(JSON.parse(posts()[0]![1].body)).not.toHaveProperty("planning_mode");
        expect(screen.getByRole("region", { name: "Task controls" })).toHaveTextContent("Planning mode: Unrestricted plan");
    });
    it("creates saved-data analysis only after explicit selection and freezes that intent through an unknown receipt", async () => {
        snapshot.task.planning_mode = "saved_analysis";
        write = async () => { throw new TypeError("unconfirmed create"); };
        show("/ui/autopilot");
        fireEvent.change(await screen.findByRole("textbox", { name: "Task goal" }), { target: { value: "Review saved fixture traffic" } });
        const selector = screen.getByRole("combobox", { name: "Planning mode" });
        fireEvent.change(selector, { target: { value: "saved_analysis" } });
        expect(screen.getByText(/Planning mode is fixed at creation and does not grant HTTP permissions/)).toBeVisible();
        fireEvent.click(screen.getByRole("button", { name: "Create task" }));
        const retry = await screen.findByRole("button", { name: "Retry same create attempt" });
        expect(selector).toBeDisabled();
        const original = posts()[0]![1];
        expect(JSON.parse(original.body)).toMatchObject({ planning_mode: "saved_analysis", goal: "Review saved fixture traffic" });
        write = async () => autopilotReply(autopilotReceipt("create"), 201);
        fireEvent.click(retry);
        const controls = await screen.findByRole("region", { name: "Task controls" });
        expect(controls).toHaveTextContent("Planning mode: Saved-data analysis");
        expect(posts()).toHaveLength(2);
        expect(posts()[1]![1].body).toBe(original.body);
        expect(new Headers(posts()[1]![1].headers).get("Idempotency-Key")).toBe(new Headers(original.headers).get("Idempotency-Key"));
    });
    it("keeps an accepted Create available without navigating after API access changes", async () => {
        let complete!: (response: Response) => void;
        write = async () => new Promise(resolve => { complete = resolve; });
        show("/ui/autopilot");
        fireEvent.change(await screen.findByRole("textbox", { name: "Task goal" }), { target: { value: "Check my fixture" } });
        await screen.findByRole("option", { name: /fixture-model/ });
        fireEvent.click(screen.getByRole("button", { name: "Create task" }));
        await waitFor(() => expect(posts()).toHaveLength(1));
        await act(async () => { setAPIToken("new-test-token"); complete(autopilotReply(autopilotReceipt("create"), 201)); });
        const open = await screen.findByRole("link", { name: "Open created task" });
        expect(screen.queryByRole("region", { name: "Task controls" })).toBeNull();
        fireEvent.click(open);
        await screen.findByRole("region", { name: "Task controls" });
        expect(posts()).toHaveLength(1);
    });
    it("shows saved planning intent in the task list without dispatching work", async () => {
        const original = fetcher.getMockImplementation()!;
        const savedTask = { ...snapshot.task, planning_mode: "saved_analysis" };
        fetcher.mockImplementation((url: string, init: RequestInit = {}) => url.startsWith("/api/v1/autopilot/tasks?") ? Promise.resolve(autopilotReply([savedTask])) : original(url, init));
        show("/ui/autopilot");
        const tasks = await screen.findByRole("region", { name: "Saved Autopilot tasks" });
        await within(tasks).findByRole("link", { name: savedTask.goal });
        expect(tasks).toHaveTextContent("Saved-data analysis");
        expect(posts()).toHaveLength(0);
    });
    it("keeps the saved task state visible when offline and refreshes only with reads", async () => {
        show(); const controls = await screen.findByRole("region", { name: "Task controls" });
        fireEvent(window, new Event("offline"));
        await waitFor(() => expect(controls).toHaveTextContent("Updates: offline"));
        expect(controls).toHaveTextContent("ready"); expect(controls).not.toHaveTextContent("cancelled");
        fireEvent.click(screen.getByRole("button", { name: "Refresh saved state" }));
        fireEvent(window, new Event("online"));
        await waitFor(() => expect(fetcher.mock.calls.filter(([url]) => url === `/api/v1/autopilot/tasks/${autopilotTaskID}`).length).toBeGreaterThan(1));
        expect(posts()).toHaveLength(0);
    });
    it("keeps scope and manual planning fixed after Start while questions remain available", async () => {
        snapshot.task.state = "waiting_user"; snapshot.task.started_at = autopilotTimestamp;
        snapshot.messages = [{ id: autopilotQuestionID, kind: "question", text: "Which recorded example should be reviewed first?", applied: false }];
        show();
        expect(await screen.findByRole("button", { name: "Ask Planner to update plan" })).toBeDisabled();
        expect(screen.getByRole("button", { name: "Save inputs and scope" })).toBeDisabled();
        expect(screen.getByRole("textbox", { name: `Answer question ${autopilotQuestionID}` })).toBeEnabled();
        expect(screen.getByRole("button", { name: "Stop task" })).toBeEnabled();
    });
    it("opens exact report and attempt deep links using only GET", async () => {
        const original = fetcher.getMockImplementation()!;
        fetcher.mockImplementation(async (url: string, init: RequestInit = {}) => {
            if (url.endsWith(`/reports/${autopilotReportID}`)) return autopilotReply({ schema_version: 1, kind: "task_report", task_id: autopilotTaskID, source_ref: autopilotReportID, source_sha256: "a".repeat(64), facts_sha256: "b".repeat(64), reporting_status: "completed", pending_steps: [], fallback: true, summary: "Saved factual report", priority_finding_ids: [], recommendations: [], limitations: [], questions: [], question_refs: [], question_count: 0, accounting: snapshot.task.usage, accounting_revision: 3, created_at: autopilotTimestamp, completion_eligible: false, manifest_complete: true });
            if (url.includes(`/reports/${autopilotReportID}/manifest?`)) return autopilotReply({ findings: [], total: 0, limit: 50, offset: 0 });
            if (url.endsWith(`/attempts/${autopilotAttemptID}`)) return autopilotReply({ ref: autopilotAttemptID, step_ref: snapshot.steps[0]!.id, delegation_ref: autopilotTaskID, finding_ref: autopilotQuestionID, run_ref: autopilotRecordingID, evidence_ref: "evidence", source_snapshot: { ref: autopilotReportID, kind: "triage_evidence", sha256: "c".repeat(64), available: true }, state: "completed", result: { verdict: "not_reproduced", completion_reason: "completed", runs: 3, completed_runs: 3, matched_runs: 0, healthy_controls: 6 } });
            return original(url, init);
        });
        show(`/ui/autopilot/${autopilotTaskID}?report=${autopilotReportID}&attempt=${autopilotAttemptID}`);
        await screen.findByText("Saved factual report");
        expect(await screen.findByRole("region", { name: "Reproduction attempt" })).toHaveTextContent("completed · not_reproduced");
        expect(screen.getByRole("region", { name: "Task report" })).toHaveTextContent(autopilotReportID);
        expect(posts()).toHaveLength(0);
    });
});

const firstPlanningTurn = "88888888-8888-4888-8888-888888888888";
const nextPlanningTurn = "99999999-9999-4999-8999-999999999999";
function unplannedTask() {
    snapshot.task.state = "planning";
    snapshot.task.plan_version = 0;
    snapshot.plans = [];
    snapshot.steps = [];
}
function planningTurn(id: string, status: string) {
    return { id, status, reply: "", ...(status === "failed" ? { failure: { code: "MODEL_UNAVAILABLE", message: "Local model server or selected model is unavailable", retryable: false } } : {}), started_at: autopilotTimestamp, finished_at: status === "running" ? "0001-01-01T00:00:00Z" : autopilotTimestamp };
}
function observePlanningTurn(id: string, status: string) {
    snapshot = structuredClone(snapshot);
    snapshot.task.revision++;
    snapshot.watermark = snapshot.task.revision;
    snapshot.events = [{ seq: snapshot.watermark, revision: snapshot.task.revision, kind: `planner_${status}`, entity_id: id, at: autopilotTimestamp }];
    snapshot.turns = [...snapshot.turns.filter(turn => turn.id !== id), planningTurn(id, status)];
}
function planningReceipt(id: string) {
    return { ...autopilotReceipt("planner_started"), turn: planningTurn(id, "running") };
}

describe("Autopilot explicit planning recovery", () => {
    it("permits a new explicit attempt after the exact accepted turn fails without a new plan", async () => {
        unplannedTask();
        write = async () => {
            const id = posts().length === 1 ? firstPlanningTurn : nextPlanningTurn;
            observePlanningTurn(id, posts().length === 1 ? "failed" : "running");
            return autopilotReply(planningReceipt(id), 202);
        };
        show();
        fireEvent.click(await screen.findByRole("button", { name: "Prepare plan" }));
        await screen.findByText("Plan accepted. The task status below describes execution.");
        await within(screen.getByRole("region", { name: "Task conversation" })).findByText(/Local model server or selected model is unavailable/);
        await waitFor(() => expect(screen.getByRole("button", { name: "Prepare plan" })).toBeEnabled());
        expect(posts()).toHaveLength(1);
        const original = new Headers(posts()[0]![1].headers).get("Idempotency-Key");
        fireEvent.click(screen.getByRole("button", { name: "Prepare plan" }));
        await waitFor(() => expect(posts()).toHaveLength(2));
        expect(new Headers(posts()[1]![1].headers).get("Idempotency-Key")).not.toBe(original);
        expect(posts()[1]![1].body).toBeUndefined();
        await waitFor(() => expect(screen.getByRole("button", { name: "Prepare plan" })).toBeDisabled());
    });
    it("does not unlock planning from a different finished turn or ordinary read revisions", async () => {
        unplannedTask();
        write = async () => { observePlanningTurn(nextPlanningTurn, "failed"); return autopilotReply(planningReceipt(firstPlanningTurn), 202); };
        show();
        fireEvent.click(await screen.findByRole("button", { name: "Prepare plan" }));
        await screen.findByText("Plan accepted. The task status below describes execution.");
        await waitFor(() => expect(screen.getByRole("region", { name: "Task controls" })).toHaveTextContent("Revision 4"));
        expect(screen.getByRole("button", { name: "Prepare plan" })).toBeDisabled();
        observePlanningTurn(nextPlanningTurn, "completed");
        fireEvent.click(screen.getByRole("button", { name: "Refresh saved state" }));
        await waitFor(() => expect(screen.getByRole("region", { name: "Task controls" })).toHaveTextContent("Revision 5"));
        expect(screen.getByRole("button", { name: "Prepare plan" })).toBeDisabled();
        expect(posts()).toHaveLength(1);
    });
    it("keeps unknown planning acceptance frozen across a new observed plan version", async () => {
        const prepared = autopilotFixture();
        unplannedTask();
        write = async () => {
            snapshot = structuredClone(prepared);
            observePlanningTurn(firstPlanningTurn, "completed");
            return autopilotReply({ error: "OUTCOME_UNKNOWN", message: "Acceptance cannot yet be confirmed", request_id: "fixture" }, 503);
        };
        show();
        fireEvent.click(await screen.findByRole("button", { name: "Prepare plan" }));
        await screen.findByRole("button", { name: "Retry same plan attempt" });
        const original = posts()[0]![1];
        fireEvent.click(screen.getByRole("button", { name: "Refresh saved state" }));
        await waitFor(() => expect(screen.getByRole("region", { name: "Task controls" })).toHaveTextContent("Revision 4"));
        expect(screen.getByRole("button", { name: "Ask Planner to update plan" })).toBeDisabled();
        const retry = screen.getByRole("button", { name: "Retry same plan attempt" });
        expect(posts()).toHaveLength(1);
        write = async () => autopilotReply(planningReceipt(firstPlanningTurn), 202);
        fireEvent.click(retry);
        await waitFor(() => expect(posts()).toHaveLength(2));
        expect(posts()[1]![1].body).toBe(original.body);
        expect(new Headers(posts()[1]![1].headers).get("Idempotency-Key")).toBe(new Headers(original.headers).get("Idempotency-Key"));
    });
});

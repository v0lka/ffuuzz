import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Route, Routes } from "react-router-dom";
import { onlineManager } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@/test/test-utils";
import AutopilotTaskPage from "@/pages/AutopilotTaskPage";
import { autopilotFixture, autopilotQuestionID, autopilotReceipt, autopilotReply, autopilotTaskID, autopilotTimestamp } from "@/test/autopilot-fixtures";
import { runtimeSettingsFixture } from "@/test/config-fixtures";
import type { AutopilotSnapshot } from "@/types/autopilot";

const delegationID = "88888888-8888-4888-8888-888888888888";
const answerID = "99999999-9999-4999-8999-999999999999";
const successorID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa";
const fetcher = vi.fn();
let snapshot: AutopilotSnapshot;
let write: (url: string, init: RequestInit) => Promise<Response>;
const posts = () => fetcher.mock.calls.filter(([, init]) => init?.method === "POST");
function advance() {
    snapshot = structuredClone(snapshot);
    snapshot.task.revision++;
    snapshot.watermark = snapshot.task.revision;
    snapshot.events = [{ seq: snapshot.watermark, revision: snapshot.task.revision, kind: "task_observed", entity_id: snapshot.task.id, at: autopilotTimestamp }];
}
function answerRole() {
    advance();
    snapshot.messages.push({ id: answerID, kind: "answer", text: "Use the saved request fixture", question_id: autopilotQuestionID, applied: false, origin_delegation_id: delegationID });
    snapshot.steps[0]!.continuation = { ...snapshot.steps[0]!.continuation!, answer_ids: [answerID], ready: true, blocker: "" };
}
function acceptedContinuation() {
    advance();
    const previous = snapshot.steps[0]!;
    previous.continued_by_step_id = successorID;
    delete previous.continuation;
    const successor = { ...previous, id: successorID, status: "pending" };
    delete successor.continued_by_step_id;
    snapshot.steps.push(successor);
    snapshot.task.plan_version = 2;
    snapshot.task.state = "running";
    snapshot.plans.push({ version: 2, constraints_ref: snapshot.task.constraints_ref, steps: [successor] });
}
function continuationReceipt() {
    const receipt = autopilotReceipt("step_continued");
    receipt.receipt!.entity_id = successorID;
    return autopilotReply(receipt, 202);
}
function show() {
    return render(<Routes><Route path="/autopilot/:id" element={<AutopilotTaskPage />} /></Routes>, { initialEntries: [`/ui/autopilot/${autopilotTaskID}`] });
}
beforeEach(() => {
    onlineManager.setOnline(true);
    snapshot = autopilotFixture();
    snapshot.task.state = "waiting_user";
    snapshot.task.started_at = autopilotTimestamp;
    snapshot.steps[0]!.status = "needs_input";
    snapshot.steps[0]!.continuation = { delegation_id: delegationID, question_ids: [autopilotQuestionID], answer_ids: [], affected_steps: 1, requires_effects_acknowledgement: false, ready: false, blocker: "WAITING_ANSWERS" };
    snapshot.delegations = [{ id: delegationID, step_id: snapshot.steps[0]!.id, plan_version: 1, status: "needs_input", cleanup_pending: false, result: { schema_version: 1, outcome: "needs_input", summary: "Find the appropriate saved request fixture", data: {}, limitations: [], questions: ["Which saved request fixture should be used?"] } }];
    snapshot.messages = [{ id: autopilotQuestionID, kind: "question", text: "Which saved request fixture should be used?", applied: false, origin_delegation_id: delegationID }];
    write = async url => { if (url.endsWith("/answers")) { answerRole(); return autopilotReply(autopilotReceipt("answer"), 202); } acceptedContinuation(); return continuationReceipt(); };
    fetcher.mockReset().mockImplementation(async (url: string, init: RequestInit = {}) => {
        if (init.method === "POST") return write(url, init);
        if (url === "/api/v1/config/runtime") return autopilotReply({ ...runtimeSettingsFixture, fields: { autopilot_enabled: { effective: "true", source: "flag" } } });
        if (url.includes("/stream?")) return new Promise<Response>((_resolve, reject) => init.signal?.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")), { once: true }));
        if (url === `/api/v1/autopilot/tasks/${autopilotTaskID}`) return autopilotReply(snapshot);
        if (url.startsWith("/api/v1/recordings?")) return autopilotReply([]);
        throw new Error(`Unexpected request ${url}`);
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => { onlineManager.setOnline(true); vi.unstubAllGlobals(); vi.restoreAllMocks(); });

describe("Autopilot answered role continuation", () => {
    it("keeps answering separate from explicit continuation and preserves the previous result", async () => {
        const previousID = snapshot.steps[0]!.id;
        show();
        expect(await screen.findByRole("button", { name: "Continue Recon" })).toBeDisabled();
        expect(screen.getByText("Recon question")).toBeVisible();
        fireEvent.change(screen.getByRole("textbox", { name: `Answer question ${autopilotQuestionID}` }), { target: { value: "Use the saved request fixture" } });
        fireEvent.click(screen.getByRole("button", { name: "Send answer" }));
        await screen.findByText("Answer accepted. The task status below describes execution.");
        await waitFor(() => expect(screen.getByRole("button", { name: "Continue Recon" })).toBeEnabled());
        expect(screen.getByRole("region", { name: "Task controls" })).toHaveTextContent("waiting_user");
        expect(posts()).toHaveLength(1);
        expect(posts()[0]![0]).toBe(`/api/v1/autopilot/tasks/${autopilotTaskID}/answers`);
        fireEvent.click(screen.getByRole("button", { name: "Continue Recon" }));
        await screen.findByRole("button", { name: "View continued step" });
        expect(posts()).toHaveLength(2);
        expect(posts()[1]![0]).toBe(`/api/v1/autopilot/tasks/${autopilotTaskID}/steps/${previousID}/continue`);
        expect(JSON.parse(posts()[1]![1].body)).toEqual({ expected_revision: 4, delegation_id: delegationID, answer_ids: [answerID], acknowledge_previous_effects: false });
        fireEvent.change(screen.getByRole("combobox", { name: "Plan version" }), { target: { value: "1" } });
        expect(screen.getByText("Find the appropriate saved request fixture")).toBeVisible();
        expect(screen.getByText(/needs_input/)).toBeVisible();
        fireEvent.click(screen.getByRole("button", { name: "View continued step" }));
        expect(screen.getByRole("combobox", { name: "Plan version" })).toHaveValue("2");
        expect(posts()).toHaveLength(2);
    });
    it("requires the explicit acknowledgement when earlier effects may repeat", async () => {
        answerRole();
        snapshot.steps[0]!.continuation!.requires_effects_acknowledgement = true;
        show();
        const resume = await screen.findByRole("button", { name: "Continue Recon" });
        expect(resume).toBeDisabled();
        expect(posts()).toHaveLength(0);
        fireEvent.click(screen.getByRole("checkbox", { name: "Acknowledge previous effects for Recon" }));
        expect(resume).toBeEnabled();
        fireEvent.click(resume);
        await waitFor(() => expect(posts()).toHaveLength(1));
        expect(JSON.parse(posts()[0]![1].body).acknowledge_previous_effects).toBe(true);
    });
    it("retains the same continuation request and key after unknown acceptance and plan replacement", async () => {
        answerRole();
        snapshot.steps[0]!.continuation!.requires_effects_acknowledgement = true;
        write = async () => { acceptedContinuation(); return autopilotReply({ error: "OUTCOME_UNKNOWN", message: "Acceptance is not confirmed", request_id: "fixture" }, 503); };
        show();
        await screen.findByRole("button", { name: "Continue Recon" });
        fireEvent.click(screen.getByRole("checkbox", { name: "Acknowledge previous effects for Recon" }));
        fireEvent.click(screen.getByRole("button", { name: "Continue Recon" }));
        await screen.findByRole("button", { name: "Retry same role continuation attempt" });
        const original = posts()[0]![1];
        expect(JSON.parse(original.body).acknowledge_previous_effects).toBe(true);
        fireEvent.click(screen.getByRole("button", { name: "Refresh saved state" }));
        await screen.findByRole("button", { name: "View continued step" });
        expect(screen.queryByRole("button", { name: "Continue Recon" })).not.toBeInTheDocument();
        expect(posts()).toHaveLength(1);
        write = async () => continuationReceipt();
        fireEvent.click(screen.getByRole("button", { name: "Retry same role continuation attempt" }));
        await screen.findByText("Role continuation accepted. The task status below describes execution.");
        expect(posts()).toHaveLength(2);
        expect(posts()[1]![1].body).toBe(original.body);
        expect(new Headers(posts()[1]![1].headers).get("Idempotency-Key")).toBe(new Headers(original.headers).get("Idempotency-Key"));
    });
    it("does not dispatch continuation on mount, refresh or reconnect", async () => {
        answerRole();
        show();
        expect(await screen.findByRole("button", { name: "Continue Recon" })).toBeEnabled();
        fireEvent.click(screen.getByRole("button", { name: "Refresh saved state" }));
        fireEvent(window, new Event("online"));
        await waitFor(() => expect(fetcher.mock.calls.filter(([url]) => url === `/api/v1/autopilot/tasks/${autopilotTaskID}`).length).toBeGreaterThan(1));
        expect(posts()).toHaveLength(0);
    });
    it("keeps host-blocked and stopped continuations disabled", async () => {
        answerRole();
        snapshot.steps[0]!.continuation = { ...snapshot.steps[0]!.continuation!, ready: false, blocker: "WORK_PENDING" };
        show();
        expect(await screen.findByRole("button", { name: "Continue Recon" })).toBeDisabled();
        expect(screen.getByText("Wait for owned work and cleanup to finish.")).toBeVisible();
        snapshot.stop_requested = true;
        snapshot.steps[0]!.continuation = { ...snapshot.steps[0]!.continuation!, ready: true, blocker: "" };
        advance();
        fireEvent.click(screen.getByRole("button", { name: "Refresh saved state" }));
        await waitFor(() => expect(screen.getByRole("region", { name: "Task controls" })).toHaveTextContent("Stop requested"));
        expect(screen.getByRole("button", { name: "Continue Recon" })).toBeDisabled();
        expect(posts()).toHaveLength(0);
    });
});

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { autopilotKeys, mergeAutopilotSnapshot, useAutopilotCommand, useAutopilotSnapshot } from "@/hooks/autopilot";
import { readAutopilotStream, useAutopilotStream } from "@/hooks/useAutopilotStream";
import { autopilotFixture, autopilotObservation, autopilotReceipt, autopilotReply, autopilotTaskID, autopilotTimestamp } from "@/test/autopilot-fixtures";
import { requireAPIToken, setAPIToken } from "@/api/access";
import { defaultAutopilotLimits, type AutopilotCreateRequest } from "@/types/autopilot";
let client: QueryClient;
const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
beforeEach(() => { client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: Infinity }, mutations: { retry: false } } }); });
afterEach(() => { client.clear(); setAPIToken(""); vi.useRealTimers(); vi.unstubAllGlobals(); vi.restoreAllMocks(); });
describe("Autopilot command identity", () => {
    it("keeps only acceptance metadata when a private turn arrives after an access change", async () => {
        let finish!: (value: Response) => void;
        const fetcher = vi.fn(() => new Promise<Response>(resolve => { finish = resolve; }));
        vi.stubGlobal("fetch", fetcher);
        const { result } = renderHook(() => useAutopilotCommand("plan", autopilotTaskID), { wrapper });
        let pending!: ReturnType<typeof result.current.submit>;
        act(() => { pending = result.current.submit(); setAPIToken("replacement"); });
        const turnID = "88888888-8888-4888-8888-888888888888";
        await act(async () => {
            finish(autopilotReply({ ...autopilotReceipt("planner_started"), turn: { id: turnID, status: "completed", reply: "private reply", started_at: autopilotTimestamp, finished_at: autopilotTimestamp } }, 202));
            expect((await pending).turn).toEqual({ id: turnID });
        });
        await waitFor(() => expect(result.current.attempt?.result?.turn).toEqual({ id: turnID }));
        await expect(result.current.submit()).resolves.toMatchObject({ turn: { id: turnID } });
        expect(fetcher).toHaveBeenCalledOnce();
    });
    it("retains the selected planning mode when retrying unknown task creation", async () => {
        let reject!: (error: unknown) => void;
        const fetcher = vi.fn().mockImplementation(() => new Promise((_resolve, failure) => { reject = failure; }));
        vi.stubGlobal("fetch", fetcher);
        const { result } = renderHook(() => useAutopilotCommand("create"), { wrapper });
        const body: AutopilotCreateRequest = { goal: "Analyze saved traffic", backend_id: "default", limits: { ...defaultAutopilotLimits }, planning_mode: "saved_analysis" };
        let pending!: Promise<unknown>;
        act(() => { pending = result.current.submit(body).catch(() => undefined); });
        expect(fetcher).toHaveBeenCalledOnce();
        body.planning_mode = "";
        await act(async () => { reject(new TypeError("unconfirmed create")); await pending; });
        await waitFor(() => expect(result.current.unknown).toBe(true));
        const original = fetcher.mock.calls[0]![1];
        expect(JSON.parse(original.body).planning_mode).toBe("saved_analysis");
        fetcher.mockResolvedValue(autopilotReply(autopilotReceipt("create"), 201));
        await act(async () => { await result.current.submit(body); });
        expect(fetcher).toHaveBeenCalledTimes(2);
        const retry = fetcher.mock.calls[1]![1];
        expect(retry.body).toBe(original.body);
        expect(new Headers(retry.headers).get("Idempotency-Key")).toBe(new Headers(original.headers).get("Idempotency-Key"));
        await waitFor(() => expect(result.current.attempt?.phase).toBe("accepted"));
    });
    it("freezes a request, deduplicates double clicks and retries unknown acceptance with the same key", async () => {
        let reject!: (error: unknown) => void;
        const fetcher = vi.fn().mockImplementation(() => new Promise((_resolve, failure) => { reject = failure; })); vi.stubGlobal("fetch", fetcher);
        const { result } = renderHook(() => useAutopilotCommand("messages", autopilotTaskID), { wrapper });
        const body = { expected_revision: 3, text: "private original draft" };
        let one!: Promise<unknown>, two!: Promise<unknown>;
        act(() => { one = result.current.submit(body).catch(() => undefined); two = result.current.submit(body).catch(() => undefined); });
        expect(fetcher).toHaveBeenCalledOnce(); body.text = "changed draft";
        await act(async () => { reject(new TypeError("private diagnostics")); await Promise.all([one, two]); });
        await waitFor(() => expect(result.current.unknown).toBe(true));
        const first = fetcher.mock.calls[0]![1];
        fetcher.mockResolvedValue(autopilotReply(autopilotReceipt("message"), 202));
        await act(async () => { await result.current.submit({ expected_revision: 99, text: "different body" }); });
        expect(fetcher).toHaveBeenCalledTimes(2);
        expect(fetcher.mock.calls[1]![1].body).toBe(first.body); expect(JSON.parse(first.body).text).toBe("private original draft");
        expect(new Headers(fetcher.mock.calls[1]![1].headers).get("Idempotency-Key")).toBe(new Headers(first.headers).get("Idempotency-Key"));
        await waitFor(() => expect(result.current.attempt?.phase).toBe("accepted"));
        expect(result.current.attempt?.error).toBeUndefined();
        expect(localStorage.length).toBe(0); expect(sessionStorage.length).toBe(0);
    });
    it.each([408, 499, 500, 503])("retains uncertainty and its request identity after HTTP %s", async status => {
        const fetcher = vi.fn().mockResolvedValue(autopilotReply({ error: "INTERRUPTED", message: "private", request_id: "x" }, status)); vi.stubGlobal("fetch", fetcher);
        const { result } = renderHook(() => useAutopilotCommand("stop", autopilotTaskID), { wrapper });
        await act(async () => { await result.current.submit().catch(() => undefined); });
        await waitFor(() => expect(result.current.unknown).toBe(true));
        expect(result.current.attempt?.error).not.toContain("private");
    });
    it("does not mint a new key when an accepted command is clicked again", async () => {
        const fetcher = vi.fn().mockResolvedValue(autopilotReply(autopilotReceipt(), 202)); vi.stubGlobal("fetch", fetcher);
        const { result } = renderHook(() => useAutopilotCommand("start", autopilotTaskID), { wrapper });
        await act(async () => { await result.current.submit({ expected_revision: 3, plan_version: 1, constraints_ref: "scope" }); });
        await act(async () => { await result.current.submit({ expected_revision: 3, plan_version: 1, constraints_ref: "scope" }); });
        expect(fetcher).toHaveBeenCalledOnce();
    });
    it("remounts and reconnects without submitting saved command attempts", async () => {
        const fetcher = vi.fn().mockResolvedValue(autopilotReply(autopilotReceipt(), 202)); vi.stubGlobal("fetch", fetcher);
        const old = renderHook(() => useAutopilotCommand("start", autopilotTaskID), { wrapper });
        await act(async () => { await old.result.current.submit({ expected_revision: 3 }); }); old.unmount();
        renderHook(() => useAutopilotCommand("start", autopilotTaskID), { wrapper });
        act(() => window.dispatchEvent(new Event("online")));
        expect(fetcher).toHaveBeenCalledOnce();
    });
    it("does not let a stale new-planning callback clear a newer unknown or accepted attempt", async () => {
        const firstID = "88888888-8888-4888-8888-888888888888", nextID = "99999999-9999-4999-8999-999999999999";
        const turn = (id: string) => ({ id, status: "failed", reply: "", failure: { code: "MODEL_UNAVAILABLE", message: "Local model unavailable", retryable: false }, started_at: autopilotTimestamp, finished_at: autopilotTimestamp });
        const receipt = (id: string) => ({ ...autopilotReceipt("planner_started"), turn: turn(id) });
        const fetcher = vi.fn().mockResolvedValue(autopilotReply(receipt(firstID), 202));
        vi.stubGlobal("fetch", fetcher);
        const snapshot = autopilotFixture();
        snapshot.turns = [turn(firstID)];
        client.setQueryData(autopilotKeys.snapshot(autopilotTaskID), snapshot);
        const { result } = renderHook(() => useAutopilotCommand("plan", autopilotTaskID), { wrapper });
        await act(async () => { await result.current.submit(); });
        await waitFor(() => expect(result.current.attempt?.phase).toBe("accepted"));
        const stale = result.current.newPlanningAttempt;
        fetcher.mockResolvedValue(autopilotReply({ error: "OUTCOME_UNKNOWN", message: "Unconfirmed acceptance", request_id: "fixture" }, 503));
        await act(async () => { await stale().catch(() => undefined); });
        await waitFor(() => expect(result.current.unknown).toBe(true));
        const nextRequest = fetcher.mock.calls[1]![1];
        expect(new Headers(nextRequest.headers).get("Idempotency-Key")).not.toBe(new Headers(fetcher.mock.calls[0]![1].headers).get("Idempotency-Key"));
        await act(async () => { await stale().catch(() => undefined); });
        expect(fetcher).toHaveBeenCalledTimes(2);
        fetcher.mockResolvedValue(autopilotReply(receipt(nextID), 202));
        await act(async () => { await result.current.retry(); });
        expect(fetcher.mock.calls[2]![1].body).toBe(nextRequest.body);
        expect(new Headers(fetcher.mock.calls[2]![1].headers).get("Idempotency-Key")).toBe(new Headers(nextRequest.headers).get("Idempotency-Key"));
        act(() => client.setQueryData(autopilotKeys.snapshot(autopilotTaskID), { ...snapshot, turns: [turn(firstID), turn(nextID)] }));
        await act(async () => { await stale().catch(() => undefined); });
        expect(fetcher).toHaveBeenCalledTimes(3);
    });
});
describe("Autopilot observation ordering", () => {
    const budgetFixture = (revision: number, budgetRevision: number, amount: number) => {
        const snapshot = autopilotFixture(revision); snapshot.budget_revision = budgetRevision;
        snapshot.task.usage = { target_attempts: amount, model_calls: amount, input_tokens: amount, output_tokens: amount, child_launches: revision, replans: revision };
        return snapshot;
    };
    it("combines a newer task with the retained newer budget, preserving task-owned launch and replan counts", () => {
        const current = budgetFixture(10, 8, 20), incoming = budgetFixture(11, 7, 10);
        const merged = mergeAutopilotSnapshot(current, incoming);
        expect(merged.task.revision).toBe(11); expect(merged.watermark).toBe(11); expect(merged.budget_revision).toBe(8);
        expect(merged.task.usage).toEqual({ target_attempts: 20, model_calls: 20, input_tokens: 20, output_tokens: 20, child_launches: 11, replans: 11 });
        expect(merged).not.toBe(current); expect(merged).not.toBe(incoming);
    });
    it("combines an older task's newer budget with the current task document", () => {
        const current = budgetFixture(10, 7, 10), incoming = budgetFixture(9, 8, 20);
        const merged = mergeAutopilotSnapshot(current, incoming);
        expect(merged.task.revision).toBe(10); expect(merged.watermark).toBe(10); expect(merged.budget_revision).toBe(8);
        expect(merged.task.usage).toEqual({ target_attempts: 20, model_calls: 20, input_tokens: 20, output_tokens: 20, child_launches: 10, replans: 10 });
    });
    it.each([7, 8])("retains budget counters when a delayed frame has revision %s and the task clock is unchanged", budgetRevision => {
        const current = budgetFixture(10, 8, 20), incoming = budgetFixture(10, budgetRevision, 10);
        expect(mergeAutopilotSnapshot(current, incoming).task.usage).toEqual(current.task.usage);
    });
    it("accepts legitimate settlement decreases at a greater budget revision", () => {
        const current = budgetFixture(10, 8, 20), incoming = budgetFixture(10, 9, 10);
        expect(mergeAutopilotSnapshot(current, incoming)).toBe(incoming);
        expect(current.task.usage.target_attempts).toBe(20);
    });
    it.each(["stop", "terminal"] as const)("accepts a fresh budget without undoing %s", latch => {
        const current = budgetFixture(10, 8, 20), incoming = budgetFixture(11, 9, 10);
        if (latch === "stop") current.stop_requested = true;
        else current.task.state = "completed";
        const merged = mergeAutopilotSnapshot(current, incoming);
        expect(merged.task.revision).toBe(10); expect(merged.task.state).toBe(current.task.state); expect(merged.stop_requested).toBe(current.stop_requested);
        expect(merged.budget_revision).toBe(9); expect(merged.task.usage.target_attempts).toBe(10);
        expect(merged.task.usage.child_launches).toBe(10); expect(merged.task.usage.replans).toBe(10);
    });
    it("latches Stop from an older task observation without rolling back the document or budget", () => {
        const current = budgetFixture(10, 8, 20), incoming = budgetFixture(9, 7, 10); incoming.stop_requested = true;
        const merged = mergeAutopilotSnapshot(current, incoming);
        expect(merged.stop_requested).toBe(true); expect(merged.task.revision).toBe(10); expect(merged.budget_revision).toBe(8); expect(merged.task.usage).toEqual(current.task.usage);
    });
    it("retains a newer budget clock even when its counters did not change", () => {
        const current = budgetFixture(10, 8, 20), incoming = budgetFixture(9, 9, 20);
        const merged = mergeAutopilotSnapshot(current, incoming);
        expect(merged.budget_revision).toBe(9); expect(merged.task.revision).toBe(10); expect(merged.task.usage).toEqual(current.task.usage);
    });
    it("does not carry another task's budget into a fresh identity", () => {
        const current = budgetFixture(10, 8, 20), incoming = budgetFixture(1, 0, 0); incoming.task.id = "88888888-8888-4888-8888-888888888888";
        expect(mergeAutopilotSnapshot(current, incoming)).toBe(incoming);
    });
    it.each(["task", "budget", "stop"] as const)("stores a combined %s update received through the real SSE hook", async fresh => {
        const current = budgetFixture(10, 8, 20);
        const incoming = fresh === "task" ? budgetFixture(11, 7, 10) : fresh === "budget" ? budgetFixture(9, 9, 10) : budgetFixture(9, 7, 10);
        if (fresh === "stop") incoming.stop_requested = true;
        client.setQueryData(autopilotKeys.snapshot(autopilotTaskID), current);
        let feed!: ReadableStreamDefaultController<Uint8Array>;
        const fetcher = vi.fn().mockResolvedValue(new Response(new ReadableStream({ start(controller) { feed = controller; } }), { headers: { "Content-Type": "text/event-stream" } })); vi.stubGlobal("fetch", fetcher);
        const { unmount } = renderHook(() => useAutopilotStream(autopilotTaskID, true), { wrapper });
        await waitFor(() => expect(feed).toBeDefined());
        const frame = autopilotObservation(incoming);
        await act(async () => feed.enqueue(new TextEncoder().encode(`id: ${frame.watermark}\nevent: snapshot\ndata: ${JSON.stringify(frame)}\n\n`)));
        const revision = fresh === "task" ? 11 : 10, amount = fresh === "budget" ? 10 : 20;
        await waitFor(() => expect(client.getQueryData(autopilotKeys.snapshot(autopilotTaskID))).toMatchObject({
            budget_revision: fresh === "budget" ? 9 : 8, watermark: revision, stop_requested: fresh === "stop",
            task: { revision, usage: { target_attempts: amount, model_calls: amount, input_tokens: amount, output_tokens: amount, child_launches: revision, replans: revision } },
        }));
        expect(client.getQueryData(autopilotKeys.snapshot(autopilotTaskID))).not.toEqual(current);
        expect(fetcher).toHaveBeenCalledOnce(); unmount();
    });
    it("rejects old revisions/watermarks and latches durable Stop and terminal state", () => {
        const newer = autopilotFixture(10), old = autopilotFixture(3);
        expect(mergeAutopilotSnapshot(newer, old)).toBe(newer);
        const stopped = { ...newer, stop_requested: true };
        expect(mergeAutopilotSnapshot(stopped, autopilotFixture(11))).toBe(stopped);
        const terminal = autopilotFixture(10); terminal.task.state = "completed";
        expect(mergeAutopilotSnapshot(terminal, autopilotFixture(11))).toBe(terminal);
    });
    it("protects a fresh stream snapshot from an older delayed REST read", async () => {
        let resolve!: (response: Response) => void;
        vi.stubGlobal("fetch", vi.fn().mockImplementation(() => new Promise<Response>(done => { resolve = done; })));
        const { result } = renderHook(() => useAutopilotSnapshot(autopilotTaskID), { wrapper });
        await waitFor(() => expect(resolve).toBeDefined());
        const newer = autopilotFixture(10); newer.task.state = "completed";
        act(() => client.setQueryData(autopilotKeys.snapshot(autopilotTaskID), newer));
        await act(async () => { resolve(autopilotReply(autopilotFixture(3))); });
        await waitFor(() => expect(result.current.data?.task.state).toBe("completed"));
        expect(result.current.data?.watermark).toBe(10);
    });
    it("parses split UTF-8 snapshot/reset frames and rejects cursor or task mismatch", async () => {
        const frame = autopilotObservation(), text = `: heartbeat\n\nid: 3\nevent: snapshot\ndata: ${JSON.stringify(frame)}\n\n`;
        const bytes = new TextEncoder().encode(text), frames: unknown[] = [];
        const stream = new ReadableStream({ start(controller) { controller.enqueue(bytes.slice(0, 29)); controller.enqueue(bytes.slice(29)); controller.close(); } });
        await readAutopilotStream(new Response(stream, { headers: { "Content-Type": "text/event-stream" } }), autopilotTaskID, new AbortController().signal, value => frames.push(value), () => {});
        expect(frames).toEqual([frame]);
        await expect(readAutopilotStream(new Response(text.replace("id: 3", "id: 9"), { headers: { "Content-Type": "text/event-stream" } }), autopilotTaskID, new AbortController().signal, () => {}, () => {})).rejects.toThrow();
        await expect(readAutopilotStream(new Response(text.replace("event: snapshot", "event: reset"), { headers: { "Content-Type": "text/event-stream" } }), autopilotTaskID, new AbortController().signal, () => {}, () => {})).rejects.toThrow();
    });
    it("resumes after its saved watermark, applies reset snapshots and ignores late frames after unmount", async () => {
        client.setQueryData(autopilotKeys.snapshot(autopilotTaskID), autopilotFixture());
        let feed!: ReadableStreamDefaultController<Uint8Array>;
        const fetcher = vi.fn().mockImplementation(async () => new Response(new ReadableStream({ start(controller) { feed = controller; } }), { headers: { "Content-Type": "text/event-stream" } })); vi.stubGlobal("fetch", fetcher);
        const { result, unmount } = renderHook(() => useAutopilotStream(autopilotTaskID, true), { wrapper });
        await waitFor(() => expect(feed).toBeDefined());
        expect(fetcher.mock.calls[0]![0]).toContain("after=3");
        const reset = autopilotObservation(autopilotFixture(400), true);
        await act(async () => feed.enqueue(new TextEncoder().encode(`id: 400\nevent: reset\ndata: ${JSON.stringify(reset)}\n\n`)));
        await waitFor(() => expect(result.current.phase).toBe("live"));
        expect(client.getQueryData(autopilotKeys.snapshot(autopilotTaskID))).toMatchObject({ watermark: 400 });
        unmount(); expect(fetcher.mock.calls.every(([, init]) => !init.method || init.method === "GET")).toBe(true);
    });
    it("pauses offline or when authorization is required without clearing task state", async () => {
        vi.spyOn(navigator, "onLine", "get").mockReturnValue(false);
        const fetcher = vi.fn(); vi.stubGlobal("fetch", fetcher);
        const saved = autopilotFixture(); client.setQueryData(autopilotKeys.snapshot(autopilotTaskID), saved);
        const { result } = renderHook(() => useAutopilotStream(autopilotTaskID, true), { wrapper });
        expect(result.current.phase).toBe("offline"); expect(fetcher).not.toHaveBeenCalled();
        act(() => requireAPIToken()); expect(result.current.phase).toBe("auth-required");
        expect(client.getQueryData(autopilotKeys.snapshot(autopilotTaskID))).toEqual(saved);
    });
});

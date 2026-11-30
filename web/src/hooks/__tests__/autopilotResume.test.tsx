import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { autopilotKeys, mergeAutopilotSnapshot } from "@/hooks/autopilot";
import { autopilotResumeRequest, useAutopilotResume } from "@/hooks/autopilotResume";
import { useAutopilotStream } from "@/hooks/useAutopilotStream";
import { setAPIToken } from "@/api/access";
import { autopilotObservation, autopilotReply, autopilotTaskID } from "@/test/autopilot-fixtures";
import { executionStartRef, pausedAutopilotFixture, resumeReceipt } from "@/test/autopilot-resume-fixtures";

let client: QueryClient;
const fetcher = vi.fn();
const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
const snapshotKey = autopilotKeys.snapshot(autopilotTaskID);
beforeEach(() => {
    client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: Infinity }, mutations: { retry: false } } });
    client.setQueryData(snapshotKey, pausedAutopilotFixture());
    fetcher.mockReset().mockImplementation(async () => autopilotReply(resumeReceipt(), 202)); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => { client.clear(); setAPIToken(""); vi.unstubAllGlobals(); });

describe("independent execution ordering", () => {
    it("keeps newer runtime metadata when task and journal revisions are equal", () => {
        const current = pausedAutopilotFixture(3), late = pausedAutopilotFixture(2);
        late.execution = { ...late.execution!, state: "running", recovery: undefined, failure: undefined };
        expect(mergeAutopilotSnapshot(current, late).execution).toEqual(current.execution);
        const running = { ...current, execution: { ...current.execution!, revision: 4, state: "running" as const, recovery: undefined } };
        expect(mergeAutopilotSnapshot(running, current).execution).toEqual(running.execution);
        expect(mergeAutopilotSnapshot(current, { ...late, execution: undefined }).execution).toEqual(current.execution);
    });
    it("merges newer execution independently and fences another instance behind task freshness", () => {
        const current = pausedAutopilotFixture(3), incoming = pausedAutopilotFixture(4);
        incoming.task = { ...incoming.task, revision: 3 }; incoming.watermark = 3;
        expect(mergeAutopilotSnapshot(current, incoming)).toMatchObject({ task: { revision: 4 }, execution: { revision: 4 } });
        incoming.execution = { ...incoming.execution!, instance_id: executionStartRef };
        expect(mergeAutopilotSnapshot(current, incoming).execution).toEqual(current.execution);
        incoming.task.revision = 4; incoming.watermark = 4;
        expect(mergeAutopilotSnapshot(current, incoming).execution).toEqual(incoming.execution);
    });
    it("uses the same ordering for actual SSE frames without submitting work", async () => {
        const current = pausedAutopilotFixture(3); client.setQueryData(snapshotKey, current);
        let stream!: ReadableStreamDefaultController<Uint8Array>;
        fetcher.mockImplementation(async () => new Response(new ReadableStream({ start(value) { stream = value; } }), { headers: { "Content-Type": "text/event-stream" } }));
        const view = renderHook(() => useAutopilotStream(autopilotTaskID, true), { wrapper });
        await waitFor(() => expect(stream).toBeDefined());
        const send = (snapshot = pausedAutopilotFixture(2)) => stream.enqueue(new TextEncoder().encode(`event: snapshot\nid: 4\ndata: ${JSON.stringify(autopilotObservation(snapshot))}\n\n`));
        act(() => send()); await waitFor(() => expect(view.result.current.phase).toBe("live"));
        expect(client.getQueryData(snapshotKey)).toMatchObject({ execution: { revision: 3 } });
        act(() => send(pausedAutopilotFixture(4))); await waitFor(() => expect(client.getQueryData(snapshotKey)).toMatchObject({ execution: { revision: 4 } }));
        expect(fetcher.mock.calls.every(([, init]) => init.method !== "POST")).toBe(true); view.unmount();
    });
    it("accepts a backwards SSE reset after the server restores an older snapshot", async () => {
        const current = pausedAutopilotFixture();
        client.setQueryData(snapshotKey, { ...current, watermark: 10, task: { ...current.task, revision: 10 } });
        let stream!: ReadableStreamDefaultController<Uint8Array>;
        fetcher.mockImplementation(async () => new Response(new ReadableStream({ start(value) { stream = value; } }), { headers: { "Content-Type": "text/event-stream" } }));
        const view = renderHook(() => useAutopilotStream(autopilotTaskID, true), { wrapper });
        await waitFor(() => expect(stream).toBeDefined());
        const restored = { ...current, watermark: 3, task: { ...current.task, revision: 3 }, events: [] };
        const send = (event: "reset" | "snapshot", snapshot: typeof restored) => {
            const data = JSON.stringify(autopilotObservation(snapshot, event === "reset"));
            act(() => stream.enqueue(new TextEncoder().encode(`event: ${event}\nid: ${snapshot.watermark}\ndata: ${data}\n\n`)));
        };
        send("reset", restored);
        await waitFor(() => expect(client.getQueryData(snapshotKey)).toMatchObject({ watermark: 3, task: { revision: 3 } }));
        expect(view.result.current.phase).toBe("live");
        send("snapshot", { ...restored, watermark: 4, task: { ...restored.task, revision: 4 } });
        await waitFor(() => expect(client.getQueryData(snapshotKey)).toMatchObject({ watermark: 4, task: { revision: 4 } }));
        view.unmount();
    });
    it("probes a completed cursor only on explicit refresh and accepts the restore reset", async () => {
        const current = pausedAutopilotFixture();
        client.setQueryData(snapshotKey, { ...current, execution: undefined, watermark: 10, task: { ...current.task, state: "completed", revision: 10 } });
        const restored = { ...current, execution: undefined, watermark: 3, task: { ...current.task, state: "interrupted" as const, revision: 3 }, events: [] };
        const data = JSON.stringify(autopilotObservation(restored, true));
        fetcher.mockImplementation(async () => new Response(`event: reset\nid: 3\ndata: ${data}\n\n`, { headers: { "Content-Type": "text/event-stream" } }));
        const view = renderHook(() => useAutopilotStream(autopilotTaskID, true), { wrapper });
        await waitFor(() => expect(view.result.current.phase).toBe("complete"));
        expect(fetcher).not.toHaveBeenCalled();
        act(() => view.result.current.retry());
        await waitFor(() => expect(client.getQueryData(snapshotKey)).toMatchObject({ watermark: 3, task: { state: "interrupted" } }));
        expect(fetcher).toHaveBeenCalledExactlyOnceWith(expect.stringMatching(/\/stream\?after=10$/), expect.not.objectContaining({ method: "POST" }));
        await waitFor(() => expect(view.result.current.phase).toBe("complete"));
        view.unmount();
    });
});

describe("explicit checkpoint recovery", () => {
    it("deduplicates hooks and double clicks before the acknowledgement arrives", async () => {
        let resolve!: (response: Response) => void;
        fetcher.mockImplementation(() => new Promise<Response>(done => { resolve = done; }));
        const first = renderHook(() => useAutopilotResume(autopilotTaskID), { wrapper });
        const second = renderHook(() => useAutopilotResume(autopilotTaskID), { wrapper });
        let left!: Promise<unknown>, right!: Promise<unknown>;
        act(() => { left = first.result.current.submit(); right = second.result.current.submit(); });
        expect(fetcher).toHaveBeenCalledOnce(); expect(left).toBe(right);
        await act(async () => { resolve(autopilotReply(resumeReceipt(), 202)); await left; });
        first.unmount(); second.unmount();
    });
    it("freezes an unknown acknowledgement and permits a new explicit recovery only for a fresh checkpoint", async () => {
        fetcher.mockRejectedValueOnce(new TypeError("PRIVATE_TRANSPORT"));
        fetcher.mockResolvedValueOnce(autopilotReply({ error: "AUTHENTICATION_REQUIRED", message: "Token required", request_id: "fixture" }, 401));
        const view = renderHook(() => useAutopilotResume(autopilotTaskID), { wrapper });
        await act(async () => { await view.result.current.submit().catch(() => {}); });
        await waitFor(() => expect(view.result.current.attempt?.phase).toBe("unknown"));
        await act(async () => { await view.result.current.submit().catch(() => {}); });
        expect(view.result.current.attempt?.phase).toBe("unknown");
        act(() => setAPIToken("replacement-token"));
        client.setQueryData(snapshotKey, pausedAutopilotFixture(2));
        await act(async () => { await view.result.current.submit(); });
        expect(fetcher.mock.calls[1]![1].body).toBe(fetcher.mock.calls[0]![1].body);
        expect(fetcher.mock.calls[2]![1].body).toBe(fetcher.mock.calls[0]![1].body);
        await act(async () => { await view.result.current.submit(); });
        expect(JSON.parse(fetcher.mock.calls[3]![1].body)).toMatchObject({ execution_revision: 2 });
        await act(async () => { await view.result.current.submit(); }); expect(fetcher).toHaveBeenCalledTimes(4);
        expect(JSON.stringify(view.result.current.attempt)).not.toContain("PRIVATE_TRANSPORT");
        expect(sessionStorage.length).toBe(0); expect(localStorage.length).toBe(0); view.unmount();
    });
    it("restores from a new QueryClient without a saved Start key or body", async () => {
        const view = renderHook(() => useAutopilotResume(autopilotTaskID), { wrapper });
        expect(fetcher).not.toHaveBeenCalled();
        await act(async () => { await view.result.current.submit(); });
        expect(JSON.parse(fetcher.mock.calls[0]![1].body)).toEqual(autopilotResumeRequest(pausedAutopilotFixture()));
        expect(new Headers(fetcher.mock.calls[0]![1].headers).has("Idempotency-Key")).toBe(false); view.unmount();
    });
    it("does not reuse a consumed execution revision merely because the task revision changed", async () => {
        const view = renderHook(() => useAutopilotResume(autopilotTaskID), { wrapper });
        await act(async () => { await view.result.current.submit(); });
        const snapshot = pausedAutopilotFixture(); snapshot.task.revision = 5; snapshot.watermark = 5;
        client.setQueryData(snapshotKey, snapshot);
        await act(async () => { await view.result.current.submit(); });
        expect(fetcher).toHaveBeenCalledOnce(); view.unmount();
    });
    it("pauses only acknowledgement waiting and remounts without an automatic POST", async () => {
        fetcher.mockImplementationOnce(() => new Promise<Response>(() => {}));
        const view = renderHook(() => useAutopilotResume(autopilotTaskID), { wrapper });
        let request!: Promise<unknown>;
        act(() => { request = view.result.current.submit().catch(() => undefined); });
        await act(async () => { view.unmount(); await request; });
        const restored = renderHook(() => useAutopilotResume(autopilotTaskID), { wrapper });
        await waitFor(() => expect(restored.result.current.attempt?.phase).toBe("unknown"));
        expect(fetcher).toHaveBeenCalledOnce();
        await act(async () => { await restored.result.current.submit(); });
        expect(fetcher).toHaveBeenCalledTimes(2);
        expect(fetcher.mock.calls[1]![1].body).toBe(fetcher.mock.calls[0]![1].body); restored.unmount();
    });
    it.each([[409, "rejected"], [500, "unknown"], [503, "unknown"]])("keeps HTTP %s separate from a successful acknowledgement", async (status, phase) => {
        fetcher.mockImplementation(async () => autopilotReply({ error: "OUTCOME_UNKNOWN", message: "PRIVATE_DIAGNOSTIC", request_id: "fixture" }, Number(status)));
        const view = renderHook(() => useAutopilotResume(autopilotTaskID), { wrapper });
        await act(async () => { await view.result.current.submit().catch(() => {}); });
        await waitFor(() => expect(view.result.current.attempt?.phase).toBe(phase));
        expect(view.result.current.attempt?.error).not.toContain("PRIVATE_DIAGNOSTIC"); view.unmount();
    });
    it.each(["waiting_user", "stopping", "completed", "cancelled"] as const)("does not submit from %s even with stale recovery metadata", async state => {
        const snapshot = pausedAutopilotFixture(); snapshot.task.state = state; client.setQueryData(snapshotKey, snapshot);
        const view = renderHook(() => useAutopilotResume(autopilotTaskID), { wrapper });
        await act(async () => { await expect(view.result.current.submit()).rejects.toThrow(); });
        expect(fetcher).not.toHaveBeenCalled(); view.unmount();
    });
    it("preserves terminal task and Stop while independently advancing execution", () => {
        const current = pausedAutopilotFixture(); current.stop_requested = true; current.task.state = "cancelled";
        const result = mergeAutopilotSnapshot(current, pausedAutopilotFixture(2));
        expect(result).toMatchObject({ stop_requested: true, task: { state: "cancelled" }, execution: { revision: 2 } });
        expect(autopilotResumeRequest(result)).toBeUndefined();
    });
});

import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { useAutopilotCommand } from "../autopilot";
import { defaultAutopilotLimits } from "@/types/autopilot";
import { autopilotReceipt, autopilotReply, autopilotTaskID } from "@/test/autopilot-fixtures";

let client: QueryClient;
const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
const body = { goal: "Same task goal", backend_id: "default", limits: { ...defaultAutopilotLimits } };
beforeEach(() => { client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: Infinity } } }); });
afterEach(() => { client.clear(); vi.unstubAllGlobals(); });

it("requires an explicit new draft to create identical task data with a new key", async () => {
    const fetcher = vi.fn().mockImplementation(async () => autopilotReply(autopilotReceipt("create"), 201)); vi.stubGlobal("fetch", fetcher);
    const { result } = renderHook(() => useAutopilotCommand("create"), { wrapper });
    await act(async () => { await result.current.submit(body); });
    await waitFor(() => expect(result.current.attempt?.phase).toBe("accepted"));
    await act(async () => { await result.current.submit(body); });
    expect(fetcher).toHaveBeenCalledOnce();
    act(() => { expect(result.current.newCreationDraft()).toBe(true); });
    expect(fetcher).toHaveBeenCalledOnce();
    await act(async () => { await result.current.submit(body); });
    expect(fetcher).toHaveBeenCalledTimes(2);
    const [first, second] = fetcher.mock.calls.map(([, init]) => init);
    expect(first.body).toBe(second.body);
    expect(new Headers(first.headers).get("Idempotency-Key")).not.toBe(new Headers(second.headers).get("Idempotency-Key"));
});

it("does not let a stale accepted callback discard a newer sending or unknown request", async () => {
    const fetcher = vi.fn().mockResolvedValue(autopilotReply(autopilotReceipt("create"), 201)); vi.stubGlobal("fetch", fetcher);
    const { result } = renderHook(() => useAutopilotCommand("create"), { wrapper });
    await act(async () => { await result.current.submit(body); });
    await waitFor(() => expect(result.current.attempt?.phase).toBe("accepted"));
    const oldNewDraft = result.current.newCreationDraft;
    act(() => { expect(oldNewDraft()).toBe(true); });
    let reject!: (error: Error) => void, pending!: Promise<unknown>;
    fetcher.mockImplementation(() => new Promise((_resolve, fail) => { reject = fail; }));
    act(() => { pending = result.current.submit(body).catch(() => undefined); expect(oldNewDraft()).toBe(false); });
    await act(async () => { reject(new TypeError("unknown delivery")); await pending; });
    await waitFor(() => expect(result.current.unknown).toBe(true));
    expect(oldNewDraft()).toBe(false); expect(result.current.newCreationDraft()).toBe(false);
    fetcher.mockResolvedValue(autopilotReply(autopilotReceipt("create"), 201));
    await act(async () => { await result.current.retry(); });
    const unknown = fetcher.mock.calls[1]![1], retry = fetcher.mock.calls[2]![1];
    expect(retry.body).toBe(unknown.body);
    expect(new Headers(retry.headers).get("Idempotency-Key")).toBe(new Headers(unknown.headers).get("Idempotency-Key"));
    await waitFor(() => expect(result.current.attempt?.phase).toBe("accepted"));
    expect(oldNewDraft()).toBe(false);
});

it("cannot reset an accepted Start as a new creation", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(autopilotReply(autopilotReceipt(), 202)));
    const { result } = renderHook(() => useAutopilotCommand("start", autopilotTaskID), { wrapper });
    await act(async () => { await result.current.submit(); });
    await waitFor(() => expect(result.current.attempt?.phase).toBe("accepted"));
    expect(result.current.newCreationDraft()).toBe(false);
});

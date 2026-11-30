import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { requireAPIToken, setAPIToken } from "@/api/access";
import { browserCaptureKeys, useBrowserCaptureCommands, useBrowserCaptureSession, useReconcileBrowserCapture } from "../browserCapture";
import { browserSessionFixture, browserSessionID } from "@/test/browser-capture-fixtures";

const fetcher = vi.fn(), clients: QueryClient[] = [];
const config = () => ({ target_url: "https://shop.example.test/products?token=PRIVATE", allowed_origins: ["https://shop.example.test"] });
function show(client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })) {
    clients.push(client);
    const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    return { ...renderHook(() => useBrowserCaptureCommands(), { wrapper }), client, wrapper };
}
beforeEach(() => { fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => { for (const client of clients.splice(0)) client.clear(); setAPIToken(""); vi.unstubAllGlobals(); });
it("retries a lost Start with the same frozen UUID and body; storage contains ownership only", async () => {
    fetcher.mockRejectedValue(new TypeError("SECRET launch diagnostics"));
    const view = show(); const draft = config();
    await act(async () => { await expect(view.result.current.start(draft)).rejects.toThrow(); });
    const first = fetcher.mock.calls[0]![1].body;
    const id = JSON.parse(first).id;
    draft.target_url = "https://changed.test/"; draft.allowed_origins.push("https://changed.test");
    await waitFor(() => expect(view.result.current.attempt).toMatchObject({ id, phase: "unknown", command: "start" }));
    expect(sessionStorage.getItem("ffuuzz.browser-capture.command.v1")).not.toMatch(/PRIVATE|https|SECRET|shop/);
    expect(view.result.current.attempt?.message).not.toMatch(/PRIVATE|SECRET/);
    fetcher.mockResolvedValue(new Response(JSON.stringify(browserSessionFixture({ id })), { status: 202 }));
    await act(async () => { await view.result.current.retryStart(); });
    expect(fetcher.mock.calls[1]![1].body).toBe(first);
    await waitFor(() => expect(view.result.current.attempt?.phase).toBe("accepted"));
});
it("shares an in-flight command across observers and keeps it alive after navigation", async () => {
    let finish!: (response: Response) => void;
    fetcher.mockImplementation(() => new Promise<Response>(resolve => { finish = resolve; }));
    const first = show(), second = show(first.client);
    let a!: Promise<unknown>, b!: Promise<unknown>;
    act(() => { a = first.result.current.start(config()); b = second.result.current.start(config()); });
    expect(fetcher).toHaveBeenCalledTimes(1);
    const id = JSON.parse(fetcher.mock.calls[0]![1].body).id;
    first.unmount();
    expect(fetcher.mock.calls[0]![1].signal.aborted).toBe(false);
    await act(async () => { finish(new Response(JSON.stringify(browserSessionFixture({ id })), { status: 202 })); await Promise.all([a, b]); });
    await waitFor(() => expect(second.result.current.attempt).toMatchObject({ id, phase: "accepted" }));
    second.unmount();
});
it("restores unknown command ownership after reload without any POST or a new ID", async () => {
    sessionStorage.setItem("ffuuzz.browser-capture.command.v1", JSON.stringify({ id: browserSessionID, command: "start", phase: "unknown" }));
    const view = show();
    expect(view.result.current.attempt).toMatchObject({ id: browserSessionID, phase: "unknown" });
    expect(view.result.current.hasDraft).toBe(false);
    await act(async () => { await expect(view.result.current.retryStart()).rejects.toThrow("no longer in memory"); });
    expect(fetcher).not.toHaveBeenCalled();
    renderHook(() => useReconcileBrowserCapture(browserSessionFixture()), { wrapper: view.wrapper });
    await waitFor(() => expect(view.result.current.attempt?.phase).toBe("accepted"));
    expect(fetcher).not.toHaveBeenCalled();
});
it("retains unknown Stop ownership, retries the same endpoint and does not claim completion", async () => {
    const view = show();
    view.client.setQueryData(browserCaptureKeys.detail(browserSessionID), browserSessionFixture());
    fetcher.mockRejectedValue(new TypeError("PRIVATE"));
    await act(async () => { await expect(view.result.current.stop(browserSessionID)).rejects.toThrow(); });
    await waitFor(() => expect(view.result.current.attempt).toMatchObject({ id: browserSessionID, command: "stop", phase: "unknown" }));
    renderHook(() => useReconcileBrowserCapture(browserSessionFixture()), { wrapper: view.wrapper });
    expect(view.result.current.attempt?.phase).toBe("unknown");
    fetcher.mockResolvedValue(new Response(JSON.stringify(browserSessionFixture({ status: "stopping" })), { status: 202 }));
    await act(async () => { await view.result.current.stop(browserSessionID); });
    expect(fetcher.mock.calls.map(([url]) => url)).toEqual(Array(2).fill(`/api/v1/browser-capture/sessions/${browserSessionID}/stop`));
    expect(view.client.getQueryData(browserCaptureKeys.detail(browserSessionID))).toMatchObject({ status: "stopping" });
    expect(view.client.getQueryData<ReturnType<typeof browserSessionFixture>>(browserCaptureKeys.detail(browserSessionID))?.completed_at).toBeUndefined();
});

it.each([[400, "INVALID_BROWSER_CAPTURE"], [409, "BROWSER_CAPTURE_CONFLICT"]])("releases an explicitly rejected Start (%s) for corrected settings with a new ID", async (status, code) => {
    fetcher.mockResolvedValue(new Response(JSON.stringify({ error: code, message: "PRIVATE", request_id: "r" }), { status: Number(status) }));
    const view = show();
    await act(async () => { await expect(view.result.current.start(config())).rejects.toThrow(); });
    await waitFor(() => expect(view.result.current.attempt?.phase).toBe("rejected"));
    const rejectedID = view.result.current.attempt!.id;
    fetcher.mockImplementation(async (_url, init) => new Response(JSON.stringify(browserSessionFixture({ ...JSON.parse(init.body) })), { status: 202 }));
    await act(async () => { await view.result.current.start({ target_url: "https://corrected.test/", allowed_origins: ["https://corrected.test"] }); });
    await waitFor(() => expect(view.result.current.attempt?.phase).toBe("accepted"));
    expect(view.result.current.attempt!.id).not.toBe(rejectedID);
    expect(fetcher.mock.calls).toHaveLength(2);
});

it("a busy rejection allows Stop of the actual active session and another Start after it settles", async () => {
    const view = show();
    fetcher.mockResolvedValue(new Response(JSON.stringify({ error: "BROWSER_CAPTURE_BUSY", message: "PRIVATE", request_id: "r" }), { status: 409 }));
    await act(async () => { await expect(view.result.current.start(config())).rejects.toThrow(); });
    await waitFor(() => expect(view.result.current.attempt?.phase).toBe("rejected"));
    const rejected = view.result.current.attempt!.id;
    fetcher.mockImplementation(async (url, init) => new Response(JSON.stringify(String(url).endsWith("/stop") ? browserSessionFixture({ status: "stopping" }) : browserSessionFixture(JSON.parse(init.body))), { status: 202 }));
    await act(async () => { await view.result.current.stop(browserSessionID); });
    expect(fetcher.mock.calls[1]![0]).toBe(`/api/v1/browser-capture/sessions/${browserSessionID}/stop`);
    view.client.setQueryData(browserCaptureKeys.detail(browserSessionID), browserSessionFixture({ status: "completed", process_exited: true, profile_removed: true }));
    let createdID = "";
    await act(async () => { createdID = (await view.result.current.start(config())).id; });
    expect(createdID).not.toBe(rejected);
    await waitFor(() => expect(view.result.current.attempt?.id).toBe(createdID));
    expect(fetcher.mock.calls).toHaveLength(3);
});

it("a rejected ID restored after reload does not prevent a new explicit Start", async () => {
    sessionStorage.setItem("ffuuzz.browser-capture.command.v1", JSON.stringify({ id: browserSessionID, command: "start", phase: "rejected" }));
    const view = show();
    expect(fetcher).not.toHaveBeenCalled();
    fetcher.mockImplementation(async (_url, init) => new Response(JSON.stringify(browserSessionFixture(JSON.parse(init.body))), { status: 202 }));
    await act(async () => { await view.result.current.start(config()); });
    await waitFor(() => expect(view.result.current.attempt?.phase).toBe("accepted"));
    expect(view.result.current.attempt!.id).not.toBe(browserSessionID);
});

it("does not pretend Stop was submitted while another command is still awaiting acknowledgement", async () => {
    let finish!: (response: Response) => void;
    fetcher.mockImplementation(() => new Promise<Response>(resolve => { finish = resolve; }));
    const view = show(); let pending!: Promise<unknown>;
    act(() => { pending = view.result.current.start(config()); });
    const id = JSON.parse(fetcher.mock.calls[0]![1].body).id;
    await act(async () => { await expect(view.result.current.stop(id)).rejects.toThrow("Wait for the current"); });
    expect(fetcher).toHaveBeenCalledTimes(1);
    await act(async () => { finish(new Response(JSON.stringify(browserSessionFixture({ id })), { status: 202 })); await pending; });
});

it("does not treat a pending Stop as the receipt for a new Start", async () => {
    let finish!: (response: Response) => void;
    fetcher.mockImplementation(() => new Promise<Response>(resolve => { finish = resolve; }));
    const view = show(); let pending!: Promise<unknown>;
    act(() => { pending = view.result.current.stop(browserSessionID); });
    await act(async () => { await expect(view.result.current.start(config())).rejects.toThrow("Stop acknowledgement"); });
    expect(fetcher).toHaveBeenCalledTimes(1);
    await act(async () => { finish(new Response(JSON.stringify(browserSessionFixture({ status: "stopping" })), { status: 202 })); await pending; });
});

it("an explicit restored-settings retry after reload keeps the original UUID", async () => {
    sessionStorage.setItem("ffuuzz.browser-capture.command.v1", JSON.stringify({ id: browserSessionID, command: "start", phase: "unknown" }));
    const view = show(); expect(fetcher).not.toHaveBeenCalled();
    fetcher.mockImplementation(async (_url, init) => new Response(JSON.stringify(browserSessionFixture(JSON.parse(init.body))), { status: 202 }));
    await act(async () => { await view.result.current.retryStart(config()); });
    expect(JSON.parse(fetcher.mock.calls[0]![1].body).id).toBe(browserSessionID);
    expect(sessionStorage.getItem("ffuuzz.browser-capture.command.v1")).not.toContain("PRIVATE");
    expect(fetcher).toHaveBeenCalledTimes(1);
});

it("cancels an older session read before publishing an acknowledged Stop", async () => {
    let signal: AbortSignal | undefined;
    fetcher.mockImplementation(async (_url, init) => {
        if (init.method === "POST") return new Response(JSON.stringify(browserSessionFixture({ status: "stopping" })), { status: 202 });
        signal = init.signal;
        return new Promise<Response>((_resolve, reject) => signal!.addEventListener("abort", () => reject(new DOMException("Read cancelled", "AbortError")), { once: true }));
    });
    const view = show();
    const observer = renderHook(() => useBrowserCaptureSession(browserSessionID), { wrapper: view.wrapper });
    await waitFor(() => expect(signal).toBeDefined());
    await act(async () => { await view.result.current.stop(browserSessionID); });
    expect(signal!.aborted).toBe(true);
    expect(view.client.getQueryData(browserCaptureKeys.detail(browserSessionID))).toMatchObject({ status: "stopping" });
    expect(fetcher.mock.calls.filter(([, init]) => init.method === "POST")).toHaveLength(1);
    observer.unmount();
});

it.each(["start", "stop"] as const)("keeps a late %s receipt without publishing its old protected details", async command => {
    let deliverReceipt!: (response: Response) => void;
    let deliverDetails!: (response: Response) => void;
    let freshSignal: AbortSignal | undefined;
    fetcher.mockImplementation((_url, init) => {
        if (init.method === "POST") return new Promise<Response>(resolve => { deliverReceipt = resolve; });
        freshSignal = init.signal;
        return new Promise<Response>(resolve => { deliverDetails = resolve; });
    });
    const reply = (session: ReturnType<typeof browserSessionFixture>, status = 200) => Response.json(session, { status });
    setAPIToken("original-test-token");
    const view = show();
    let pending!: Promise<unknown>;
    act(() => { pending = command === "start" ? view.result.current.start(config()) : view.result.current.stop(browserSessionID); });
    const id = command === "start" ? JSON.parse(String(fetcher.mock.calls[0]![1].body)).id : browserSessionID;
    act(() => { requireAPIToken(); setAPIToken("replacement-test-token"); });
    const observer = renderHook(() => useBrowserCaptureSession(id), { wrapper: view.wrapper });
    await waitFor(() => expect(freshSignal).toBeDefined());

    // Resolve the old command first while a read under the new token is still pending.
    await act(async () => { deliverReceipt(reply(browserSessionFixture({ id, ...config() }), 202)); await pending; });
    expect(freshSignal?.aborted).toBe(false);
    expect(view.client.getQueryData(browserCaptureKeys.detail(id))).toBeUndefined();
    await waitFor(() => expect(view.result.current.attempt).toMatchObject({ id, command, phase: "accepted" }));
    expect(sessionStorage.getItem("ffuuzz.browser-capture.command.v1")).not.toContain("PRIVATE");
    const fresh = browserSessionFixture({ id, target_url: "https://fresh.test/", allowed_origins: ["https://fresh.test"] });
    await act(async () => deliverDetails(reply(fresh)));
    await waitFor(() => expect(observer.result.current.data).toEqual(fresh));
});

it.each([false, true])("refreshes authorized detail after a late Start and a pre-admission read (read still pending: %s)", async holdRead => {
    let deliverReceipt!: (response: Response) => void;
    let deliverMissing!: (response: Response) => void;
    let firstSignal: AbortSignal | undefined;
    let id = "", reads = 0;
    const missing = () => Response.json({ error: "BROWSER_CAPTURE_NOT_FOUND", message: "Missing", request_id: "r" }, { status: 404 });
    fetcher.mockImplementation((_url, init) => {
        if (init.method === "POST") return new Promise<Response>(resolve => { deliverReceipt = resolve; });
        if (++reads !== 1) return Promise.resolve(Response.json(browserSessionFixture({ id, status: "running" })));
        firstSignal = init.signal;
        return holdRead ? new Promise<Response>(resolve => { deliverMissing = resolve; }) : Promise.resolve(missing());
    });
    setAPIToken("original-test-token");
    const view = show();
    let pending!: Promise<unknown>;
    act(() => { pending = view.result.current.start(config()); });
    id = JSON.parse(String(fetcher.mock.calls[0]![1].body)).id;
    act(() => { requireAPIToken(); setAPIToken("replacement-test-token"); });
    const observer = renderHook(() => useBrowserCaptureSession(id), { wrapper: view.wrapper });
    await waitFor(() => expect(reads).toBe(1));
    if (!holdRead) await waitFor(() => expect(observer.result.current.isError).toBe(true));

    await act(async () => {
        deliverReceipt(Response.json(browserSessionFixture({ id, status: "starting", ...config() }), { status: 202 }));
        await pending;
    });
    if (holdRead) {
        expect(reads).toBe(1);
        expect(firstSignal?.aborted).toBe(false);
        await act(async () => deliverMissing(missing()));
    }
    await waitFor(() => expect(observer.result.current.data?.status).toBe("running"));
    expect(reads).toBe(2);
    expect(observer.result.current.data?.target_url).not.toContain("PRIVATE");
    expect(new Headers(fetcher.mock.calls[2]![1].headers).get("Authorization")).toBe("Bearer replacement-test-token");
});

import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within, createTestQueryClient } from "@/test/test-utils";
import { BrowserCapture } from "../BrowserCapture";
import { setAPIToken } from "@/api/access";
import { browserCaptureKeys } from "@/hooks/browserCapture";
import { browserRecordingID, browserSessionFixture, browserSessionID } from "@/test/browser-capture-fixtures";
import type { BrowserCaptureSession } from "@/types/browserCapture";

const fetcher = vi.fn();
let available = true, current: BrowserCaptureSession | undefined, loseStart = false;
const reply = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
const posts = () => fetcher.mock.calls.filter(([, init]) => init.method === "POST");
function show(path = "/ui/recordings") {
    const client = createTestQueryClient();
    return { client, ...render(<QueryClientProvider client={client}><BrowserCapture /></QueryClientProvider>, { initialEntries: [path] }) };
}
async function open() { fireEvent.click(screen.getByRole("button", { name: "Configure browser capture" })); await screen.findByRole("button", { name: "Open browser and start recording" }); }
async function fill() {
    await screen.findByText("Installed Chrome is available.");
    fireEvent.change(screen.getByRole("textbox", { name: "Test browser target URL" }), { target: { value: "https://shop.example.test/products" } });
    fireEvent.change(screen.getByRole("textbox", { name: "Test browser allowed origins" }), { target: { value: "https://shop.example.test" } });
}
beforeEach(() => {
    available = true; current = undefined; loseStart = false;
    fetcher.mockReset().mockImplementation(async (raw: string, init: RequestInit) => {
        const url = new URL(raw, "https://local.test"), p = url.pathname;
        if (p.endsWith("/availability")) return reply({ available, code: available ? "AVAILABLE" : "CHROME_NOT_FOUND" });
        if (p.endsWith("/sessions") && init.method === "POST") {
            if (loseStart) throw new TypeError("PRIVATE launch output");
            const draft = JSON.parse(init.body as string);
            current = browserSessionFixture({ ...draft }); return reply(current, 202);
        }
        if (p.endsWith("/stop")) { current = { ...current!, status: "stopping" }; return reply(current, 202); }
        if (p.endsWith("/recordings")) return reply({ items: [{ id: browserRecordingID, recording_id: browserRecordingID, body_truncated: false, method: "GET", origin: "https://shop.example.test", path: "/products", response_status: 200, created_at: browserSessionFixture().created_at }], offset: Number(url.searchParams.get("offset")), limit: 10, has_more: false });
        if (p.endsWith("/sessions")) return reply({ items: current ? [current] : [], offset: Number(url.searchParams.get("offset")), limit: 10, has_more: false });
        return current ? reply(current) : reply({ error: "BROWSER_CAPTURE_NOT_FOUND", message: "Private URL should never be shown", request_id: "private" }, 404);
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => { setAPIToken(""); vi.unstubAllGlobals(); });
it("stays compact without new reads until opened, and missing Chrome never launches or installs anything", async () => {
    available = false; show(); expect(fetcher).not.toHaveBeenCalled();
    await open(); await screen.findByText(/Google Chrome was not found/);
    expect(screen.getByRole("button", { name: "Open browser and start recording" })).toBeDisabled();
    expect(posts()).toHaveLength(0);
    expect(fetcher.mock.calls.every(([url]) => !/install|download/.test(url))).toBe(true);
});
it("requires explicit target scope, shows real counters and hiding controls never sends Stop", async () => {
    show(); await open(); await fill();
    fireEvent.change(screen.getByRole("textbox", { name: "Test browser allowed origins" }), { target: { value: "https://other.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Open browser and start recording" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Include the target origin"); expect(posts()).toHaveLength(0);
    fireEvent.change(screen.getByRole("textbox", { name: "Test browser allowed origins" }), { target: { value: "https://shop.example.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Open browser and start recording" }));
    await screen.findByText("Chrome has started and recording is active. The target page may still be loading.");
    const session = screen.getByRole("region", { name: "Selected browser session" });
    expect(within(session).getByText("Confirmed saves").parentElement).toHaveTextContent("8");
    expect(within(session).queryByRole("link", { name: "Use in a campaign" })).toBeNull();
    expect(within(session).queryByRole("progressbar")).toBeNull();
    expect(screen.getByRole("textbox", { name: "Test browser allowed origins" })).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "Hide browser controls" }));
    expect(screen.getByText(/Hiding controls or leaving/)).toBeVisible();
    expect(posts()).toHaveLength(1);
    fireEvent.click(screen.getByRole("button", { name: "Configure browser capture" }));
    await screen.findByRole("button", { name: "Stop recording and close browser" });
    expect(posts()).toHaveLength(1);
});
it("keeps a lost Start acknowledgement and retries exactly that intent without leaking errors", async () => {
    loseStart = true; show(); await open(); await fill();
    fireEvent.click(screen.getByRole("button", { name: "Open browser and start recording" }));
    await screen.findByText(/Command outcome is not confirmed/);
    expect(document.body).not.toHaveTextContent(/PRIVATE|Private URL/);
    expect(screen.getByRole("button", { name: "Open browser and start recording" })).toBeDisabled();
    expect(posts()).toHaveLength(1); const body = posts()[0]![1].body;
    loseStart = false; fireEvent.click(screen.getByRole("button", { name: "Retry same start" }));
    await screen.findByRole("button", { name: "Stop recording and close browser" });
    expect(posts()).toHaveLength(2); expect(posts()[1]![1].body).toBe(body);
});
it.each(["BROWSER_CAPTURE_NOT_FOUND", "ROUTE_NOT_FOUND"])("reconciles Stop 404 with code %s without resubmitting Start", async code => {
    loseStart = true;
    const original = fetcher.getMockImplementation()!;
    fetcher.mockImplementation((raw, init) => String(raw).endsWith("/stop")
        ? Promise.resolve(reply({ error: code, message: "PRIVATE", request_id: "r" }, 404))
        : original(raw, init));
    const { client } = show(); await open(); await fill();
    fireEvent.click(screen.getByRole("button", { name: "Open browser and start recording" }));
    await screen.findByRole("button", { name: "Retry same start" });
    const body = posts()[0]![1].body;
    const { id } = JSON.parse(body);
    fireEvent.click(screen.getByRole("button", { name: "Stop owned session" }));

    // A specific missing-session response restores the original Start, including reload ownership.
    const command = code === "BROWSER_CAPTURE_NOT_FOUND" ? "start" : "stop";
    await waitFor(() => expect(client.getQueryData(browserCaptureKeys.command)).toMatchObject({ id, command, phase: "unknown" }));
    expect(JSON.parse(sessionStorage.getItem("ffuuzz.browser-capture.command.v1")!)).toEqual({ id, command, phase: "unknown", ...(command === "stop" ? { unresolvedStart: true } : {}) });
    expect(posts()).toHaveLength(2);
    expect(posts()[1]![0]).toContain(`/sessions/${id}/stop`);
    if (command === "stop") {
        expect(screen.queryByRole("button", { name: "Retry same start" })).toBeNull();
        return;
    }
    loseStart = false;
    fireEvent.click(await screen.findByRole("button", { name: "Retry same start" }));
    await screen.findByRole("button", { name: "Stop recording and close browser" });
    expect(posts()).toHaveLength(3);
    expect(posts()[2]![1].body).toBe(body);
});
it("restores a lost Start when a Stop retry confirms the missing session after reload", async () => {
    loseStart = true;
    let stopCount = 0;
    const original = fetcher.getMockImplementation()!;
    fetcher.mockImplementation(async (raw, init) => {
        if (!String(raw).endsWith("/stop")) return original(raw, init);
        if (++stopCount === 1) throw new TypeError("Stop delivery unknown");
        return reply({ error: "BROWSER_CAPTURE_NOT_FOUND", message: "Missing", request_id: "r" }, 404);
    });
    const view = show(); await open(); await fill();
    fireEvent.click(screen.getByRole("button", { name: "Open browser and start recording" }));
    await screen.findByRole("button", { name: "Retry same start" });
    const originalBody = JSON.parse(String(posts()[0]![1].body));
    fireEvent.click(screen.getByRole("button", { name: "Stop owned session" }));
    await waitFor(() => expect(view.client.getQueryData(browserCaptureKeys.command)).toMatchObject({ command: "stop", phase: "unknown", unresolvedStart: true }));
    expect(JSON.parse(sessionStorage.getItem("ffuuzz.browser-capture.command.v1")!)).toEqual({ id: originalBody.id, command: "stop", phase: "unknown", unresolvedStart: true });

    // The second Stop uses restored ownership while the original target settings stay private.
    view.unmount(); show();
    fireEvent.click(await screen.findByRole("button", { name: "Stop owned session" }));
    fireEvent.click(await screen.findByText("Restore original start settings", { selector: "summary" }));
    fireEvent.change(screen.getByRole("textbox", { name: "Original browser target URL" }), { target: { value: originalBody.target_url } });
    fireEvent.change(screen.getByRole("textbox", { name: "Original browser allowed origins" }), { target: { value: originalBody.allowed_origins.join("\n") } });
    expect(posts()).toHaveLength(3);
    loseStart = false;
    fireEvent.click(screen.getByRole("button", { name: "Retry start with restored settings" }));
    await screen.findByRole("button", { name: "Stop recording and close browser" });
    expect(JSON.parse(String(posts()[3]![1].body))).toEqual(originalBody);
});

it.each([401, 403])("keeps a lost Start retryable when its next attempt gets %s", async status => {
    loseStart = true;
    let deny = false;
    const original = fetcher.getMockImplementation()!;
    fetcher.mockImplementation(async (raw, init) => {
        if (deny && String(raw).endsWith("/sessions") && init.method === "POST") {
            return reply({ error: "AUTHENTICATION_REQUIRED", message: "API token is required", request_id: "r" }, status);
        }
        return original(raw, init);
    });
    show(); await open(); await fill();
    fireEvent.click(screen.getByRole("button", { name: "Open browser and start recording" }));
    const retry = await screen.findByRole("button", { name: "Retry same start" });
    deny = true;
    fireEvent.click(retry);
    await screen.findByText(/Restore access, then check this same session/);
    act(() => setAPIToken("restored-test-token"));
    deny = false; loseStart = false;
    expect(posts()).toHaveLength(2);
    fireEvent.click(screen.getByRole("button", { name: "Retry same start" }));
    await screen.findByRole("button", { name: "Stop recording and close browser" });
    expect(posts().map(([, init]) => init.body)).toEqual(Array(3).fill(posts()[0]![1].body));
});

it("restores an interrupted session after restart with recordings, without launching Chrome", async () => {
    current = browserSessionFixture({ status: "interrupted", partial: true, reason: "APPLICATION_EXIT", process_exited: true, profile_removed: true, completed_at: "2026-11-02T10:01:00Z" });
    show(`/ui/recordings?browser_session=${browserSessionID}`);
    await screen.findByText("Session interrupted");
    expect(await screen.findByRole("link", { name: /shop.example.test.*66666666/ })).toHaveAttribute("href", `/ui/recordings/${browserRecordingID}`);
    expect(screen.getByText(/capture is incomplete/)).toBeVisible(); expect(posts()).toHaveLength(0);
});
it("shows Stop acknowledgement as stopping and waits for final server confirmations", async () => {
    current = browserSessionFixture(); const view = show(`/ui/recordings?browser_session=${browserSessionID}`);
    fireEvent.click(await screen.findByRole("button", { name: "Stop recording and close browser" }));
    await screen.findByText("Closing browser"); expect(screen.queryByText("Recording ended")).toBeNull();
    expect(posts()).toHaveLength(1);
    const completed = browserSessionFixture({ status: "completed", process_exited: true, profile_removed: true, completed_at: "2026-11-02T10:00:40Z" });
    act(() => { view.client.setQueryData(browserCaptureKeys.detail(browserSessionID), completed); });
    await screen.findByText("Recording ended"); expect(screen.queryByRole("button", { name: "Stop recording and close browser" })).toBeNull();
    expect(within(screen.getByRole("region", { name: "Selected browser session" })).getAllByText("Confirmed")).toHaveLength(2);
    fireEvent.click(screen.getByRole("button", { name: "Hide browser controls" }));
    expect(screen.getByText("Open controls to inspect the saved session and its recordings.")).toBeVisible();
    expect(screen.queryByText(/Open controls to check or stop/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Configure browser capture" }));
    expect(within(await screen.findByRole("region", { name: "Selected browser session" })).getAllByText("Confirmed")).toHaveLength(2);
    expect(posts()).toHaveLength(1);
});
it("does not show blocked URL paths, query strings or raw read errors", async () => {
    current = browserSessionFixture({ partial: true, last_blocked_reason: "https://secret.test/private?token=PRIVATE", last_blocked_origin: "https://cdn.example.test:8443/private?token=PRIVATE" });
    const view = show(`/ui/recordings?browser_session=${browserSessionID}`); await screen.findByText(/Last blocked reason/);
    expect(document.body).not.toHaveTextContent(/secret.test|PRIVATE/);
    expect(screen.getByText("https://cdn.example.test:8443")).toBeVisible();
    fetcher.mockRejectedValue(new Error("PRIVATE /secret/path"));
    fireEvent.click(screen.getByRole("button", { name: "Refresh browser session" }));
    await screen.findByText(/Showing any saved state/);
    expect(screen.queryByText("Chrome has started and recording is active. The target page may still be loading.")).toBeNull();
    expect(screen.getByText(/The current browser state is not confirmed/)).toBeVisible();
    expect(document.body).not.toHaveTextContent(/secret.test|PRIVATE/);
    expect(view.client.getQueryData(browserCaptureKeys.detail(browserSessionID))).toBeDefined();
});

it("does not promise Stop or profile cleanup for an unknown historical process after restart", async () => {
    current = browserSessionFixture({ status: "interrupted", partial: true, reason: "SERVER_RESTARTED", process_exited: false, profile_removed: false, completed_at: "2026-11-02T10:01:00Z" });
    show(`/ui/recordings?browser_session=${browserSessionID}`);
    await screen.findByText(/cannot take control of an unknown historical browser/);
    expect(screen.queryByRole("button", { name: "Stop recording and close browser" })).toBeNull();
    expect(posts()).toHaveLength(0);
});

it("uses each recording's own endpoint metadata and preserves deleted membership", async () => {
    current = browserSessionFixture({ status: "completed", process_exited: true, profile_removed: true });
    const original = fetcher.getMockImplementation()!;
    fetcher.mockImplementation((raw, init) => String(raw).includes(`/sessions/${browserSessionID}/recordings`) ? Promise.resolve(reply({ items: [
        { id: browserRecordingID, recording_id: browserRecordingID, method: "POST", origin: "https://api.other.test:8443", path: "/upload", response_status: 413, body_truncated: true, created_at: current!.created_at },
        { id: "77777777-1111-4111-8111-111111111111", recording_id: null, body_truncated: false, created_at: current!.created_at },
    ], offset: 0, limit: 10, has_more: false })) : original(raw, init));
    show(`/ui/recordings?browser_session=${browserSessionID}`);
    expect(await screen.findByRole("link", { name: /POST https:\/\/api.other.test:8443\/upload/ })).toHaveAttribute("href", `/ui/recordings/${browserRecordingID}`);
    expect(screen.getByRole("link", { name: "Use in a campaign" })).toHaveAttribute("href", `/ui/campaigns/new?recording_id=${browserRecordingID}`);
    expect(screen.getByText(/HTTP 413.*Truncated/)).toBeVisible();
    expect(screen.getByText(/Recording removed; saved session membership remains/)).toBeVisible();
});

it("keeps Previous available after a failed history page without submitting commands", async () => {
    const original = fetcher.getMockImplementation()!;
    fetcher.mockImplementation((raw, init) => {
        const url = new URL(raw, "https://local.test");
        if (url.pathname.endsWith("/sessions") && init.method !== "POST") return Promise.resolve(Number(url.searchParams.get("offset")) ? reply({ error: "UNAVAILABLE", message: "PRIVATE", request_id: "r" }, 503) : reply({ items: [], offset: 0, limit: 10, has_more: true }));
        return original(raw, init);
    });
    show(); await open();
    fireEvent.click(screen.getByText("Saved browser sessions", { selector: "summary" }));
    const pages = screen.getByRole("navigation", { name: "Browser session pages" });
    await waitFor(() => expect(within(pages).getByRole("button", { name: "Next" })).toBeEnabled());
    fireEvent.click(within(pages).getByRole("button", { name: "Next" }));
    await screen.findByText(/Browser history could not be read/);
    expect(within(pages).getByRole("button", { name: "Previous" })).toBeEnabled();
    fireEvent.click(within(pages).getByRole("button", { name: "Previous" }));
    await screen.findByText("No saved browser sessions on this page.");
    expect(posts()).toHaveLength(0);
});

it("recovers from a busy Start by stopping the actual session, then permits a new intent", async () => {
    const original = fetcher.getMockImplementation()!; let rejected = false;
    fetcher.mockImplementation((raw, init) => {
        if (String(raw).endsWith("/sessions") && init.method === "POST" && !rejected) {
            rejected = true; current = browserSessionFixture();
            return Promise.resolve(reply({ error: "BROWSER_CAPTURE_BUSY", message: "PRIVATE", request_id: "r" }, 409));
        }
        return original(raw, init);
    });
    const view = show(); await open(); await fill();
    fireEvent.click(screen.getByRole("button", { name: "Open browser and start recording" }));
    await screen.findByText(/Another browser session is active/);
    expect(screen.queryByText(/Command outcome is not confirmed/)).toBeNull();
    fireEvent.click(screen.getByText("Saved browser sessions", { selector: "summary" }));
    fireEvent.click(await screen.findByRole("button", { name: /^https:\/\/shop.example.test Recording active/ }));
    const stop = await screen.findByRole("button", { name: "Stop recording and close browser" });
    expect(stop).toBeEnabled(); fireEvent.click(stop);
    await screen.findByText("Closing browser");
    current = browserSessionFixture({ status: "completed", process_exited: true, profile_removed: true });
    act(() => { view.client.setQueryData(browserCaptureKeys.detail(browserSessionID), current); });
    await waitFor(() => expect(screen.getByRole("button", { name: "Open browser and start recording" })).toBeEnabled());
    fireEvent.click(screen.getByRole("button", { name: "Open browser and start recording" }));
    await screen.findByText("Chrome has started and recording is active. The target page may still be loading.");
    const starts = posts().filter(([url]) => String(url).endsWith("/sessions"));
    expect(starts).toHaveLength(2);
    expect(JSON.parse(starts[1]![1].body).id).not.toBe(JSON.parse(starts[0]![1].body).id);
});

it("lets a reloaded unknown Start explicitly restore original SPA settings under the same ID", async () => {
    sessionStorage.setItem("ffuuzz.browser-capture.command.v1", JSON.stringify({ id: browserSessionID, command: "start", phase: "unknown" }));
    show(); await screen.findByText("Restore original start settings", { selector: "summary" });
    expect(posts()).toHaveLength(0);
    fireEvent.click(screen.getByText("Restore original start settings", { selector: "summary" }));
    fireEvent.change(screen.getByRole("textbox", { name: "Original browser target URL" }), { target: { value: "https://shop.example.test/#/dashboard" } });
    fireEvent.change(screen.getByRole("textbox", { name: "Original browser allowed origins" }), { target: { value: "https://shop.example.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Retry start with restored settings" }));
    await screen.findByText("Chrome has started and recording is active. The target page may still be loading.");
    expect(posts()).toHaveLength(1);
    expect(JSON.parse(posts()[0]![1].body)).toEqual({ id: browserSessionID, target_url: "https://shop.example.test/#/dashboard", allowed_origins: ["https://shop.example.test"] });
});

it.each([
    { code: "BROWSER_CAPTURE_NOT_FOUND", active: false },
    { code: "BROWSER_CAPTURE_NOT_FOUND", active: true },
    { code: "ROUTE_NOT_FOUND", active: false },
])("forgets only an exact missing receipt ($code, active: $active)", async ({ code, active }) => {
    const storageKey = "ffuuzz.browser-capture.command.v1";
    sessionStorage.setItem(storageKey, JSON.stringify({ id: browserSessionID, command: "start", phase: "accepted" }));
    if (active) current = browserSessionFixture({ id: "77777777-1111-4111-8111-111111111111" });
    const original = fetcher.getMockImplementation()!;
    fetcher.mockImplementation((raw, init) => String(raw).endsWith(`/sessions/${browserSessionID}`)
        ? Promise.resolve(reply({ error: code, message: "Missing", request_id: "r" }, 404))
        : original(raw, init));
    show(`/ui/recordings?browser_session=${browserSessionID}`);
    await screen.findByText(/This session was not found/);
    expect(screen.getByRole("button", { name: "Open browser and start recording" })).toBeDisabled();
    if (code !== "BROWSER_CAPTURE_NOT_FOUND") {
        expect(screen.queryByRole("button", { name: "Forget missing receipt" })).toBeNull();
        return;
    }

    fireEvent.click(await screen.findByRole("button", { name: "Forget missing receipt" }));
    await waitFor(() => expect(sessionStorage.getItem(storageKey)).toBeNull());
    expect(posts()).toHaveLength(0);
    if (active) {
        await screen.findByRole("button", { name: "Stop recording and close browser" });
        expect(screen.getByRole("button", { name: "Open browser and start recording" })).toBeDisabled();
        return;
    }
    await fill();
    fireEvent.click(screen.getByRole("button", { name: "Open browser and start recording" }));
    await screen.findByRole("button", { name: "Stop recording and close browser" });
    expect(posts()).toHaveLength(1);
    expect(JSON.parse(String(posts()[0]![1].body)).id).not.toBe(browserSessionID);
});

it.each([false, true])("clears stale cached detail and history after an exact 404 (another active session: %s)", async active => {
    const storageKey = "ffuuzz.browser-capture.command.v1";
    sessionStorage.setItem(storageKey, JSON.stringify({ id: browserSessionID, command: "start", phase: "accepted" }));
    current = browserSessionFixture();
    const original = fetcher.getMockImplementation()!;
    const other = browserSessionFixture({ id: "77777777-1111-4111-8111-111111111111" });
    let restored = false;
    fetcher.mockImplementation((raw, init) => {
        const url = new URL(raw, "https://local.test");
        if (restored && url.pathname.endsWith(`/sessions/${browserSessionID}`)) {
            return Promise.resolve(reply({ error: "BROWSER_CAPTURE_NOT_FOUND", message: "Missing", request_id: "r" }, 404));
        }
        if (active && url.pathname.endsWith("/sessions") && init.method !== "POST") {
            return Promise.resolve(reply({ items: restored ? [other] : [current, other], offset: 0, limit: 10, has_more: false }));
        }
        if (active && url.pathname.endsWith(`/sessions/${other.id}`)) return Promise.resolve(reply(other));
        return original(raw, init);
    });
    const { client } = show(`/ui/recordings?browser_session=${browserSessionID}`);
    await screen.findByRole("button", { name: "Stop recording and close browser" });
    await waitFor(() => expect(client.getQueryData([...browserCaptureKeys.history, 0])).toMatchObject({ items: expect.arrayContaining([expect.objectContaining({ id: browserSessionID })]) }));

    // A fresh exact 404 must supersede the cached active session from before the restore.
    restored = true;
    current = undefined;
    fireEvent.click(screen.getByRole("button", { name: "Refresh browser session" }));
    const forget = await screen.findByRole("button", { name: "Forget missing receipt" });
    expect(client.getQueryData(browserCaptureKeys.detail(browserSessionID))).toMatchObject({ status: "running" });
    expect(screen.queryByRole("button", { name: "Stop recording and close browser" })).toBeNull();
    fireEvent.click(forget);
    await waitFor(() => expect(sessionStorage.getItem(storageKey)).toBeNull());
    await waitFor(() => expect(client.getQueryData([...browserCaptureKeys.history, 0])).toMatchObject({ items: active ? [other] : [] }));
    expect(client.getQueryData(browserCaptureKeys.detail(browserSessionID))).toBeUndefined();
    expect(posts()).toHaveLength(0);
    if (active) {
        expect(await screen.findByRole("button", { name: "Stop recording and close browser" })).toBeEnabled();
        expect(screen.getByRole("button", { name: "Open browser and start recording" })).toBeDisabled();
    } else {
        await waitFor(() => expect(screen.getByRole("button", { name: "Open browser and start recording" })).toBeEnabled());
    }
});

it("keeps final metadata settlement distinct from browser exit and profile cleanup", async () => {
    current = browserSessionFixture({ status: "completed", completed_at: "2026-11-02T10:01:00Z", finalization_pending: true, process_exited: true, profile_removed: true, partial: true });
    show(`/ui/recordings?browser_session=${browserSessionID}`);
    await screen.findByText("Session save could not be confirmed");
    expect(screen.getByText(/Final session state has not been confirmed as saved/)).toBeVisible();
    expect(screen.queryByRole("button", { name: "Stop recording and close browser" })).toBeNull();
    expect(screen.getByRole("button", { name: "Open browser and start recording" })).toBeDisabled();
    expect(within(screen.getByRole("region", { name: "Selected browser session" })).getAllByText("Confirmed")).toHaveLength(2);
    expect(posts()).toHaveLength(0);
});

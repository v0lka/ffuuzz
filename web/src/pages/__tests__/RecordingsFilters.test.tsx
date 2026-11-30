import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useQueryClient, type QueryClient } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@/test/test-utils";
import RecordingsPage from "../RecordingsPage";
import { recordingFixture } from "@/test/api-fixtures";
import { emptyCaptureFixture } from "@/test/capture-fixtures";
import { browserSessionID } from "@/test/browser-capture-fixtures";
import { targetOrigin } from "@/utils/target";

const origins = [{ scheme: "http", host: "example.test", port: 80 }, { scheme: "https", host: "example.test", port: 443 }, { scheme: "http", host: "example.test", port: 8080 }];
const sessions = origins.map((target, index) => ({ ...recordingFixture, id: `origin-recording-${index}`, target: { ...target, path: "/api" }, entries: undefined }));
const tree = origins.map(origin => ({ ...origin, origin: targetOrigin(origin), recording_count: 1, paths: [{ segment: "api", full_path: "/api", recording_count: 1, children: [] }] }));
const fetcher = vi.fn();
const reply = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
let client: QueryClient;
let download: (params: URLSearchParams) => Promise<Response>;
function CaptureClient() { client = useQueryClient(); return null; }
function show() { return render(<><CaptureClient /><RecordingsPage /></>, { initialEntries: ["/ui/recordings"] }); }
const requests = (path: string) => fetcher.mock.calls.filter(([url]) => new URL(url, "https://local.test").pathname === `/api/v1/recordings${path}`);
const paramsOf = (call: unknown[]) => Object.fromEntries(new URL(String(call[0]), "https://local.test").searchParams);
const chooseOrigin = async (origin: typeof origins[number]) => {
    fireEvent.click(await screen.findByText(targetOrigin(origin), { selector: "button" }));
    await waitFor(() => expect(within(screen.getByRole("table")).getAllByRole("row")).toHaveLength(2));
    await waitFor(() => expect(paramsOf(requests("").slice(-1)[0]!)).toMatchObject({ scheme: origin.scheme, host: origin.host, port: String(origin.port) }));
};

beforeEach(() => {
    download = async () => reply({ sessions: [] });
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
    fetcher.mockReset().mockImplementation(async (raw: string) => {
        const url = new URL(raw, "https://local.test"), params = url.searchParams;
        if (url.pathname.endsWith("/capture-status")) return reply(emptyCaptureFixture);
        if (url.pathname.endsWith("/recordings/tree/page")) return reply({ items: tree, counts_scope: "page" });
        if (url.pathname.endsWith("/campaigns")) return reply([]);
        if (url.pathname.endsWith("/recordings/export")) return download(params);
        if (url.pathname.endsWith("/recordings")) return reply(sessions.filter(row =>
            (!params.has("host") || row.target.host === params.get("host")) && (!params.has("scheme") || row.target.scheme === params.get("scheme"))
            && (!params.has("port") || row.target.port === Number(params.get("port"))) && (!params.has("path_prefix") || row.target.path.startsWith(params.get("path_prefix")!))));
        throw new Error(`Unexpected request ${raw}`);
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => { vi.unstubAllGlobals(); vi.restoreAllMocks(); });

it("keeps an unacknowledged browser start visible in an empty traffic workspace", async () => {
    const key = "ffuuzz.browser-capture.command.v1";
    sessionStorage.setItem(key, JSON.stringify({ id: browserSessionID, command: "start", phase: "unknown" }));
    const otherwise = fetcher.getMockImplementation()!;
    fetcher.mockImplementation((raw: string, init?: RequestInit) => {
        const { pathname } = new URL(raw, "https://local.test");
        if (pathname === "/api/v1/recordings" || pathname === "/api/v1/traffic/activity") return Promise.resolve(reply([]));
        if (pathname.endsWith(`/sessions/${browserSessionID}`)) return Promise.resolve(reply({ error: "BROWSER_CAPTURE_NOT_FOUND", message: "Not found" }, 404));
        return otherwise(raw, init);
    });
    try {
        show();
        expect(await screen.findByText("No recordings yet")).toBeVisible();
        expect(await screen.findByRole("button", { name: "Check command session" })).toBeVisible();
        expect(screen.queryByRole("heading", { name: "Collect your first traffic" })).toBeNull();
        expect(fetcher.mock.calls.some(([url]) => url === "/api/v1/traffic/activity")).toBe(true);
        expect(fetcher.mock.calls.some(([url]) => url === "/api/v1/dashboard/summary")).toBe(false);
        expect(fetcher.mock.calls.every(([, init]) => init?.method === "GET")).toBe(true);
    } finally { sessionStorage.removeItem(key); }
});

// The same host can expose several independent capture origins.
describe("recording origin filters and downloads", () => {
    it.each(origins)("lists and exports only $scheme:$port for a selected endpoint", async origin => {
        localStorage.setItem("ffuuzz:tree-expanded", JSON.stringify([targetOrigin(origin)]));
        show(); fireEvent.click(await screen.findByText("api", { selector: "button" }));
        await waitFor(() => expect(paramsOf(requests("").slice(-1)[0]!)).toEqual({ scheme: origin.scheme, host: origin.host, port: String(origin.port), path_prefix: "/api", limit: "20", offset: "0" }));
        await waitFor(() => expect(within(screen.getByRole("table")).getAllByRole("row")).toHaveLength(2));
        expect(screen.getByRole("table")).toHaveTextContent(`${targetOrigin(origin)}/api`);
        fireEvent.click(screen.getByRole("button", { name: "Export" }));
        await waitFor(() => expect(requests("/export")).toHaveLength(1));
        expect(paramsOf(requests("/export")[0]!)).toEqual({ scheme: origin.scheme, host: origin.host, port: String(origin.port), path_prefix: "/api" });
        await waitFor(() => expect(screen.getByRole("button", { name: "Export" })).toBeEnabled());
    });
    it("keeps all three origins in separate cache entries and restores a manual host-only search", async () => {
        show(); await screen.findByRole("table");
        fireEvent.change(screen.getByPlaceholderText("Filter by..."), { target: { value: "example.test" } });
        await waitFor(() => expect(paramsOf(requests("").slice(-1)[0]!)).toEqual({ host: "example.test", limit: "20", offset: "0" }));
        for (const origin of origins) {
            await chooseOrigin(origin);
            const cached = client.getQueryData(["recordings", "list", { ...origin, path_prefix: undefined, limit: 20, offset: 0 }]);
            expect(cached).toEqual([expect.objectContaining({ target: { ...origin, path: "/api" } })]);
        }
        fireEvent.click(screen.getByRole("button", { name: "Clear endpoint filter" }));
        await waitFor(() => expect(paramsOf(requests("").slice(-1)[0]!)).toEqual({ host: "example.test", limit: "20", offset: "0" }));
        await waitFor(() => expect(within(screen.getByRole("table")).getAllByRole("row")).toHaveLength(4));
    });
    it("shows a failed export and retries its original origin after selection changes", async () => {
        let finish!: (response: Response) => void;
        download = () => new Promise<Response>(resolve => { finish = resolve; });
        show(); await chooseOrigin(origins[0]!);
        fireEvent.click(screen.getByRole("button", { name: "Export" }));
        expect(await screen.findByRole("button", { name: "Exporting..." })).toBeDisabled();
        await act(async () => finish(reply({ error: "EXPORT_FAILED", message: "Export could not be prepared", request_id: "export-request" }, 503)));
        expect(await screen.findByRole("alert")).toHaveTextContent("EXPORT_FAILED");
        expect(screen.getByRole("alert")).toHaveTextContent("export-request");
        await chooseOrigin(origins[1]!); download = async () => reply({ sessions: [] });
        fireEvent.click(screen.getByRole("button", { name: "Retry export" }));
        await waitFor(() => expect(requests("/export")).toHaveLength(2));
        expect(paramsOf(requests("/export")[1]!)).toEqual(paramsOf(requests("/export")[0]!));
        expect(paramsOf(requests("/export")[1]!)).toEqual({ scheme: "http", host: "example.test", port: "80" });
        await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
        expect(screen.getByRole("table")).toHaveTextContent("https://example.test:443/api");
    });
});

// Closing confirmation or changing filters must not lose the submitted deletion identity.
describe("individual recording deletion", () => {
    it.each([409, "network"] as const)("keeps busy/error/retry state after a %s failure", async failure => {
        const original = fetcher.getMockImplementation()!;
        let fail!: () => void;
        let attempts = 0;
        fetcher.mockImplementation((url: string, init: RequestInit) => {
            if (init.method !== "DELETE") return original(url, init);
            if (++attempts > 1) return Promise.resolve(new Response(null, { status: 204 }));
            return new Promise<Response>((resolve, reject) => {
                fail = () => failure === "network" ? reject(new TypeError("Connection interrupted"))
                    : resolve(reply({ error: "IN_USE", message: "Recording is used by a campaign", request_id: "recording-delete-request" }, failure));
            });
        });
        show(); await screen.findByRole("table");
        const id = sessions[0]!.id;
        fireEvent.click(screen.getByRole("button", { name: `Delete recording ${id}` }));
        fireEvent.click(within(screen.getByRole("dialog", { hidden: true })).getByRole("button", { name: "Delete", hidden: true }));
        expect(screen.queryByRole("dialog", { hidden: true })).not.toBeInTheDocument();
        expect(await screen.findByText(`Deleting recording ${id}…`)).toBeInTheDocument();
        expect(screen.getByRole("button", { name: `Delete recording ${id}` })).toBeDisabled();
        expect(attempts).toBe(1);

        fireEvent.change(screen.getByPlaceholderText("Filter by..."), { target: { value: "other.test" } });
        await waitFor(() => expect(paramsOf(requests("").slice(-1)[0]!)).toMatchObject({ host: "other.test" }));
        await act(async () => fail());
        const alert = await screen.findByRole("alert");
        expect(alert).toHaveTextContent(`Could not delete recording ${id}`);
        expect(alert).toHaveTextContent(failure === "network" ? "Connection interrupted" : "recording-delete-request");
        expect(attempts).toBe(1);

        const readsBeforeRetry = requests("").length;
        fireEvent.click(screen.getByRole("button", { name: "Retry recording deletion" }));
        await waitFor(() => expect(attempts).toBe(2));
        const deletions = fetcher.mock.calls.filter(([, init]) => init.method === "DELETE");
        expect(deletions.map(([url]) => url)).toEqual([`/api/v1/recordings/${id}`, `/api/v1/recordings/${id}`]);
        await waitFor(() => expect(requests("").length).toBeGreaterThan(readsBeforeRetry));
        await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
        expect(screen.queryByRole("button", { name: "Retry recording deletion" })).not.toBeInTheDocument();
    });
});

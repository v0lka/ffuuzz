import { beforeEach, afterEach, describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent, waitFor, within, act } from "@/test/test-utils";
import CrawlPage from "@/pages/CrawlPage";
import type { CrawlConfig, CrawlJob } from "@/types/crawl";
import { crawlOperation } from "@/test/crawl-fixtures";
import { APIAccess } from "@/components/APIAccess";
import { setAPIToken } from "@/api/access";

vi.mock("@/hooks/trafficActivity", async importOriginal => ({
    ...await importOriginal<typeof import("@/hooks/trafficActivity")>(),
    useTrafficActivity: () => ({ data: [], error: null }),
}));

const fetcher = vi.fn();
const id = "11111111-1111-4111-8111-111111111111";
let job: CrawlJob, failStart: boolean, failStatus: boolean, failStop: boolean;
let submitted: CrawlConfig[];
const respond = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status, headers: status === 202 ? { Location: `/api/v1/operations/${crawlOperation.id}` } : {} });
beforeEach(() => {
    submitted = []; failStart = false; failStatus = false; failStop = false;
    job = { id, mode: "http", target_url: "http://target.test/", status: "RUNNING", created_at: "2026-10-16T10:00:00Z", updated_at: "2026-10-16T10:00:00Z", stats: { requests: 2, discovered: 1, visited: 1, recorded: 1, skipped: 0, errors: 0 }, recording_ids: ["recording-1"], partial: false };
    fetcher.mockReset().mockImplementation(async (url: string, init: RequestInit = {}) => {
        if (url === "/api/v1/crawl" && init.method === "POST") { submitted.push(JSON.parse(String(init.body))); return failStart ? respond({ error: "CRAWLER_BUSY", message: "another crawl is active", request_id: "start-request" }, 409) : respond(crawlOperation, 202); }
        if (url.endsWith("/status")) return failStatus ? respond({ error: "GET_FAILED", message: "temporarily unavailable", request_id: "status-request" }, 503) : respond(job);
        if (url.endsWith("/stop")) { if (failStop) return respond({ error: "STOP_FAILED", message: "could not stop", request_id: "stop-request" }, 500); job = { ...job, status: "STOPPED", partial: true, messages: ["request limit reached"] }; return respond(job); }
        throw new Error(`Unexpected request ${url}`);
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => { setAPIToken(""); vi.unstubAllGlobals(); });
const show = (query = "") => render(<CrawlPage />, { initialEntries: [`/ui/crawl${query}`] });
async function target() { fireEvent.change(screen.getByLabelText("Crawl target URL"), { target: { value: "http://target.test/" } }); }
describe("Crawler workflow", () => {
    it("keeps pending Stop and its errors scoped to the selected crawl", async () => {
        const second = "22222222-2222-4222-8222-222222222222";
        const stops = new Map<string, (response: Response) => void>();
        const base = fetcher.getMockImplementation()!;
        fetcher.mockImplementation((url: string, init: RequestInit = {}) => {
            if (url.endsWith("/stop")) return new Promise<Response>(resolve => { stops.set(url, resolve); });
            if (url.includes(second) && url.endsWith("/status")) return respond({ ...job, id: second, recording_ids: ["second-recording"] });
            return base(url, init);
        });
        show("?id=" + id);
        await screen.findByText("RUNNING");
        fireEvent.click(screen.getByRole("button", { name: "Stop crawl" }));
        await waitFor(() => expect(stops.size).toBe(1));
        fireEvent.click(screen.getByText("Open a saved crawl"));
        fireEvent.change(screen.getByLabelText("Open crawl job ID"), { target: { value: second } });
        fireEvent.click(screen.getByRole("button", { name: "Open job" }));
        await screen.findByRole("link", { name: "second-recording" });
        const stop = screen.getByRole("button", { name: "Stop crawl" });
        expect(stop).toBeEnabled();
        fireEvent.click(stop);
        await waitFor(() => expect(stops.size).toBe(2));
        await act(async () => { stops.get(`/api/v1/crawl/${id}/stop`)!(respond({ error: "STOP_FAILED", message: "old stop failed", request_id: "old-stop" }, 500)); });
        expect(screen.queryByText(/old-stop/)).not.toBeInTheDocument();
        expect(screen.getByRole("button", { name: "Stopping crawl…" })).toBeDisabled();
        await act(async () => { stops.get(`/api/v1/crawl/${second}/stop`)!(respond({ ...job, id: second, status: "STOPPED" })); });
    });
    it("keeps the finished snapshot when an earlier Stop acknowledgement arrives", async () => {
        let finishStop!: (response: Response) => void;
        const base = fetcher.getMockImplementation()!;
        fetcher.mockImplementation((url: string, init: RequestInit = {}) => {
            if (url.endsWith("/stop")) return new Promise<Response>(resolve => { finishStop = resolve; });
            return base(url, init);
        });
        show("?id=" + id);
        await screen.findByText("RUNNING");
        fireEvent.click(screen.getByRole("button", { name: "Stop crawl" }));
        await waitFor(() => expect(finishStop).toBeDefined());
        const earlier = { ...job, status: "STOPPING" };
        job = { ...job, status: "FINISHED", updated_at: "2026-10-16T10:00:02Z", recording_ids: ["saved-final"] };
        fireEvent.click(screen.getByRole("button", { name: "Refresh crawl status" }));
        await screen.findByRole("link", { name: "saved-final" });
        await act(async () => { finishStop(respond(earlier)); });
        expect(screen.getByText("FINISHED")).toBeInTheDocument();
        expect(screen.getByRole("link", { name: "saved-final" })).toBeInTheDocument();
    });
    it("keeps the fresh crawl snapshot when Stop replies after reauthentication", async () => {
        setAPIToken("old");
        let finishStop!: (response: Response) => void;
        const base = fetcher.getMockImplementation()!;
        fetcher.mockImplementation((url: string, init: RequestInit = {}) => {
            if (url === "/healthz") return Promise.resolve(new Response(null, { status: 200 }));
            if (url.endsWith("/stop")) return new Promise<Response>(resolve => { finishStop = resolve; });
            return base(url, init);
        });
        render(<><APIAccess /><CrawlPage /></>, { initialEntries: ["/ui/crawl?id=" + id] });
        await screen.findByRole("link", { name: "recording-1" });
        fireEvent.click(screen.getByRole("button", { name: "Stop crawl" }));
        await waitFor(() => expect(finishStop).toBeDefined());
        job = { ...job, status: "FINISHED", recording_ids: ["fresh-after-reauth"] };
        fireEvent.click(screen.getByRole("button", { name: "API access: token set" }));
        fireEvent.change(screen.getByLabelText("API token"), { target: { value: "new" } });
        fireEvent.click(screen.getByRole("button", { name: "Check and apply" }));
        await screen.findByRole("link", { name: "fresh-after-reauth" });
        await act(async () => { finishStop(respond({ ...job, status: "STOPPED", recording_ids: ["old-stop-recording"] })); });
        expect(screen.getByRole("link", { name: "fresh-after-reauth" })).toBeInTheDocument();
        expect(screen.queryByRole("link", { name: "old-stop-recording" })).not.toBeInTheDocument();
    });
    it("starts once with bounded defaults including depth zero, then exposes stop and recording results", async () => {
        show(); await target(); fireEvent.change(screen.getByLabelText("Maximum depth"), { target: { value: "0" } });
        const start = screen.getByRole("button", { name: "Start crawl" }); fireEvent.click(start); fireEvent.click(start);
        const region = await screen.findByRole("region", { name: "Crawl job" });
        await within(region).findByText("RUNNING"); expect(submitted).toHaveLength(1);
        expect(submitted[0]).toMatchObject({ mode: "http", max_depth: 0, max_requests: 1000, rps: 5, respect_robots: true, allowed_methods: ["GET", "HEAD"] });
        expect(within(region).getByRole("link", { name: "recording-1" })).toHaveAttribute("href", "/ui/recordings/recording-1");
        fireEvent.click(within(region).getByRole("button", { name: "Stop crawl" }));
        await within(region).findByText("STOPPED"); expect(within(region).getByText(/Partial results/)).toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Edit as a new crawl attempt" }));
        await waitFor(() => expect(screen.getByRole("button", { name: "Start crawl" })).toBeEnabled());
    });
    it("validates JSON draft types without losing entered credentials or starting a job", async () => {
        show(); await target(); fireEvent.change(screen.getByLabelText("Crawl headers JSON"), { target: { value: '{"Authorization":"private"}' } });
        fireEvent.click(screen.getByRole("button", { name: "Start crawl" }));
        expect(screen.getByRole("alert")).toHaveTextContent("invalid value types"); expect(submitted).toHaveLength(0);
        expect(screen.getByLabelText("Crawl headers JSON")).toHaveValue('{"Authorization":"private"}');
    });
    it("sends auth, Unicode HTTP login and explicit browser steps without persisting credentials", async () => {
        show(); await target(); fireEvent.change(screen.getByLabelText("Crawl mode"), { target: { value: "browser" } });
        fireEvent.change(screen.getByLabelText("Crawl headers JSON"), { target: { value: '{"Authorization":["private-token"]}' } });
        fireEvent.change(screen.getByLabelText("Crawl cookies JSON"), { target: { value: '{"sid":"private-cookie"}' } });
        fireEvent.click(screen.getByRole("button", { name: "Add HTTP login step", hidden: true }));
        fireEvent.change(screen.getByLabelText("Login 1 body"), { target: { value: "пароль" } });
        fireEvent.click(screen.getByRole("button", { name: "Add browser step" })); fireEvent.click(screen.getByRole("button", { name: "Add browser step" }));
        fireEvent.change(screen.getByLabelText("Browser 2 action"), { target: { value: "fill" } });
        fireEvent.change(screen.getByLabelText("Browser 2 selector"), { target: { value: "#password" } });
        fireEvent.change(screen.getByLabelText("Browser 2 value"), { target: { value: "private-browser" } });
        fireEvent.click(screen.getByRole("button", { name: "Start crawl" })); await screen.findByRole("region", { name: "Crawl job" });
        expect(submitted[0]).toMatchObject({ headers: { Authorization: ["private-token"] }, cookies: { sid: "private-cookie" }, browser_steps: [{ action: "navigate", url: "http://target.test/" }, { action: "fill", selector: "#password", value: "private-browser" }] });
        expect(new TextDecoder().decode(Uint8Array.from(atob(submitted[0]!.login[0]!.body_b64!), char => char.charCodeAt(0)))).toBe("пароль");
        expect(localStorage.length).toBe(0);
        expect(JSON.stringify(sessionStorage)).not.toMatch(/private-token|private-cookie|private-browser|пароль|body_b64/);
        await waitFor(() => expect(screen.getByLabelText("Crawl headers JSON")).toHaveValue("{}"));
    });
    it("preserves backend errors, retries status reads and restores existing jobs by ID", async () => {
        failStatus = true; show(`?id=${id}`);
        expect(await screen.findByRole("alert")).toHaveTextContent("status-request");
        failStatus = false; fireEvent.click(screen.getByRole("button", { name: "Refresh crawl status" })); await screen.findByText("RUNNING");
        failStop = true; fireEvent.click(screen.getByRole("button", { name: "Stop crawl" }));
        await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent("stop-request"));
    });
    it("preserves a rejected start and requires explicit editing as a new attempt", async () => {
        failStart = true; show(); await target(); fireEvent.click(screen.getByRole("button", { name: "Start crawl" }));
        expect(await screen.findByRole("alert")).toHaveTextContent("start-request");
        expect(screen.getByLabelText("Crawl target URL")).toHaveValue("http://target.test/");
        expect(screen.getByRole("button", { name: "Start crawl" })).toBeDisabled();
        fireEvent.click(screen.getByRole("button", { name: "Edit as a new crawl attempt" }));
        await waitFor(() => expect(screen.getByRole("button", { name: "Start crawl" })).toBeEnabled());
    });
    it("does not send browser-only settings in HTTP mode after switching back", async () => {
        show(); await target(); fireEvent.change(screen.getByLabelText("Crawl mode"), { target: { value: "browser" } });
        fireEvent.click(screen.getByRole("button", { name: "Add browser step" }));
        fireEvent.change(screen.getByLabelText("Crawl mode"), { target: { value: "http" } });
        fireEvent.click(screen.getByRole("button", { name: "Start crawl" })); await screen.findByRole("region", { name: "Crawl job" });
        expect(submitted[0]).not.toHaveProperty("browser_steps"); expect(submitted[0]).not.toHaveProperty("browser_step_timeout_ms");
    });
    it("polls an active job and stops polling after a terminal status", async () => {
        vi.useFakeTimers(); const view = show(`?id=${id}`);
        try {
            await act(async () => { await vi.advanceTimersByTimeAsync(10); });
            expect(screen.getByText("RUNNING")).toBeInTheDocument();
            job = { ...job, status: "FINISHED", updated_at: "2026-10-16T10:00:02Z" };
            await act(async () => { await vi.advanceTimersByTimeAsync(1600); });
            expect(screen.getByText("FINISHED")).toBeInTheDocument();
            const count = fetcher.mock.calls.length;
            await act(async () => { await vi.advanceTimersByTimeAsync(6000); });
            expect(fetcher).toHaveBeenCalledTimes(count);
        } finally { view.unmount(); vi.useRealTimers(); }
    });
    it("keeps settings after a lost reply and retries the exact saved request before clearing credentials", async () => {
        fetcher.mockImplementationOnce(async () => { throw new TypeError("lost response"); });
        show(); await target();
        fireEvent.change(screen.getByLabelText("Crawl headers JSON"), { target: { value: '{"Authorization":["private-token"]}' } });
        fireEvent.click(screen.getByRole("button", { name: "Start crawl" }));
        expect(await screen.findByRole("alert")).toHaveTextContent("Acceptance is unknown");
        expect(fetcher).toHaveBeenCalledOnce(); expect(screen.queryByRole("region", { name: "Crawl job" })).not.toBeInTheDocument();
        expect(screen.getByLabelText("Crawl target URL")).toBeDisabled();
        expect(screen.getByLabelText("Crawl headers JSON")).toHaveValue('{"Authorization":["private-token"]}');
        const original = fetcher.mock.calls[0]![1];
        fireEvent.click(screen.getByRole("button", { name: "Retry same crawl attempt" }));
        const region = await screen.findByRole("region", { name: "Crawl job" }); await within(region).findByText("RUNNING");
        const posts = fetcher.mock.calls.filter(([, init]) => init.method === "POST");
        expect(posts).toHaveLength(2); expect(posts[1]![1].headers).toEqual(original.headers); expect(posts[1]![1].body).toBe(original.body);
        await waitFor(() => expect(screen.getByLabelText("Crawl headers JSON")).toHaveValue("{}"));
        expect(JSON.stringify(sessionStorage)).not.toContain("private-token");
    });
    it("keeps receipt acceptance separate from job execution and pauses observation without stopping the crawl", async () => {
        const base = fetcher.getMockImplementation()!; let complete = false, signal: AbortSignal | undefined;
        fetcher.mockImplementation((url: string, init: RequestInit = {}) => {
            if (url === "/api/v1/crawl") return respond({ ...crawlOperation, status: "QUEUED", resource_id: undefined }, 202);
            if (url === `/api/v1/operations/${crawlOperation.id}`) {
                signal = init.signal as AbortSignal;
                return complete ? respond(crawlOperation) : new Promise(() => {});
            }
            return base(url, init);
        });
        show(); await target(); fireEvent.click(screen.getByRole("button", { name: "Start crawl" }));
        await screen.findByText(/Crawl start accepted \(QUEUED\)/);
        expect(screen.queryByRole("region", { name: "Crawl job" })).not.toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Pause checking crawl start" }));
        expect(await screen.findByRole("alert")).toHaveTextContent("Checking paused"); expect(signal?.aborted).toBe(true);
        expect(fetcher.mock.calls.some(([url]) => url.endsWith("/stop"))).toBe(false);
        complete = true; fireEvent.click(screen.getByRole("button", { name: "Continue checking crawl start" }));
        const region = await screen.findByRole("region", { name: "Crawl job" }); await within(region).findByText("RUNNING");
        expect(fetcher.mock.calls.filter(([, init]) => init.method === "POST")).toHaveLength(1);
        expect(screen.getByText("Crawl job ready. Follow its execution status above.")).toBeInTheDocument();
    });
    it("restores an accepted receipt without starting or observing automatically", async () => {
        sessionStorage.setItem("ffuuzz.crawl-creation.v1:start_crawl", JSON.stringify({ key: "saved-key", receipt: crawlOperation }));
        show(); expect(fetcher).not.toHaveBeenCalled();
        expect(screen.getByText(/Start operation completed/)).toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Continue checking crawl start" }));
        const region = await screen.findByRole("region", { name: "Crawl job" }); await within(region).findByText("RUNNING");
        expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
});

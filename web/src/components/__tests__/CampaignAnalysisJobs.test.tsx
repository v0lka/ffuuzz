import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter, useLocation } from "react-router-dom";
import { QueryClientProvider } from "@tanstack/react-query";
import { render as renderUnwrapped, renderHook } from "@testing-library/react";
import { act, createTestQueryClient, render, screen, fireEvent, waitFor, within } from "@/test/test-utils";
import { setAPIToken } from "@/api/access";
import { analysisJobKeys, useAnalysisJobSubmission } from "@/hooks/analysisJobs";
import { CampaignAnalysisJobs } from "@/components/CampaignAnalysisJobs";
import { jobFixture, jobItemFixture } from "@/test/analysis-job-fixtures";
import type { AnalysisJob, AnalysisJobItem } from "@/types/analysisJobs";

const fetcher = vi.fn(); const reply = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value });
let jobs: AnalysisJob[], items: AnalysisJobItem[], historyPages: boolean, itemPages: boolean;
let post: (path: string, init: RequestInit) => Promise<ReturnType<typeof reply>>;
const writes = () => fetcher.mock.calls.filter(([, init]) => init?.method === "POST");
function expectSameWrite() {
    const [first, second] = writes();
    expect(second![0]).toBe(first![0]);
    const { method, headers, body } = first![1];
    expect(second![1]).toMatchObject({ method, headers, body });
}
const terminal = (status: AnalysisJob["status"] = "partial"): AnalysisJob => ({ ...jobFixture, status, queued: 0, running: 0, succeeded: 3, failed: 2, finished_at: "2026-10-17T12:05:00Z" });
function Location() { return <output data-testid="location">{useLocation().search}</output>; }
function show(query = "") { return render(<><CampaignAnalysisJobs campaignId="campaign-1" /><Location /></>, { initialEntries: [`/ui/campaigns/campaign-1${query}`] }); }
const saved = () => screen.getByRole("region", { name: "Saved analysis jobs" });
const selected = () => screen.getByRole("region", { name: "Selected analysis job" });
async function openCreate() { fireEvent.click(await screen.findByRole("button", { name: "Batch LLM analyze" })); await waitFor(() => expect(screen.getByRole("button", { name: "Create analysis job" })).toBeEnabled()); }

beforeEach(() => {
    jobs = [jobFixture]; items = [jobItemFixture]; historyPages = false; itemPages = false;
    post = async () => reply({ error: "UNEXPECTED_WRITE", message: "Unexpected write" }, 500);
    fetcher.mockReset().mockImplementation(async (raw: string, init?: RequestInit) => {
        const url = new URL(raw, "https://local.test"), offset = Number(url.searchParams.get("offset"));
        if (init?.method === "POST") return post(url.pathname, init);
        if (url.pathname === "/api/v1/campaigns/campaign-1/analysis-jobs") return reply(historyPages ? offset === 0 ? Array.from({ length: 20 }, (_, i) => ({ ...terminal(), job_id: `job-${i + 1}` })) : [{ ...terminal(), job_id: "older-job" }] : jobs, !historyPages && !jobs.length ? 204 : 200);
        if (url.pathname.endsWith("/items")) return reply(itemPages ? offset === 0 ? Array.from({ length: 50 }, (_, i) => ({ ...jobItemFixture, ordinal: i + 1, finding_id: `finding-${i + 1}` })) : [{ ...jobItemFixture, ordinal: 51, finding_id: "finding-51" }] : items, !items.length ? 204 : 200);
        const job = jobs.find(row => url.pathname === `/api/v1/analysis-jobs/${row.job_id}`) ?? (url.pathname.endsWith("older-job") ? { ...terminal(), job_id: "older-job" } : undefined);
        if (job) return reply(job);
        return reply({ error: "NOT_FOUND", message: "Job not found", request_id: "job-404" }, 404);
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => { vi.unstubAllGlobals(); setAPIToken(""); });

describe("Durable batch analysis workflow", () => {
    it("bounds a stuck receipt body and retries with its original key", async () => {
        vi.useFakeTimers();
        const client = createTestQueryClient();
        const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
        let completeOld!: (job: AnalysisJob) => void;
        const old = new Promise<AnalysisJob>(resolve => { completeOld = resolve; });
        post = async () => writes().length === 1 ? { ok: true, status: 202, json: () => old } : reply({ ...jobFixture, job_id: "recovered-job" }, 202);
        try {
            const first = renderHook(() => useAnalysisJobSubmission("campaign-1"), { wrapper });
            let timedOut!: Promise<unknown>;
            await act(async () => {
                timedOut = first.result.current.submit({ mode: "missing" }).catch(error => error);
                await vi.advanceTimersByTimeAsync(0);
            });
            const signal = writes()[0]![1].signal;
            first.unmount();
            await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });
            expect(await timedOut).toMatchObject({ name: "AbortError" });
            expect(signal?.aborted).toBe(true);
            const reopened = renderHook(() => useAnalysisJobSubmission("campaign-1"), { wrapper });
            expect(reopened.result.current.attempt?.phase).toBe("unknown");
            await act(async () => { expect(await reopened.result.current.submit(undefined)).toBe("recovered-job"); });
            expect(writes()[1]![1].headers).toEqual(writes()[0]![1].headers);
            expect(writes()[1]![1].body).toEqual(writes()[0]![1].body);
            await act(async () => { completeOld(jobFixture); await vi.advanceTimersByTimeAsync(0); });
            expect(client.getQueryData(["local-command", "analysis-job", "campaign-1", undefined])).toEqual({ phase: "accepted", jobId: "recovered-job" });
            reopened.unmount();
        } finally {
            client.clear();
            vi.useRealTimers();
        }
    });
    it("keeps the original submission identity across a card remount", async () => {
        jobs = [];
        post = async () => { throw new TypeError("Lost receipt"); };
        const client = createTestQueryClient();
        const view = (visible: boolean) => <QueryClientProvider client={client}><MemoryRouter>{visible && <CampaignAnalysisJobs campaignId="campaign-1" />}</MemoryRouter></QueryClientProvider>;
        const screenView = renderUnwrapped(view(true));
        await openCreate();
        fireEvent.click(screen.getByRole("button", { name: "Create analysis job" }));
        await screen.findByRole("button", { name: "Retry same submission" });
        screenView.rerender(view(false));
        screenView.rerender(view(true));
        fireEvent.click(screen.getByRole("button", { name: "Batch LLM analyze" }));
        fireEvent.click(await screen.findByRole("button", { name: "Retry same submission" }));
        await waitFor(() => expect(writes()).toHaveLength(2));
        expectSameWrite();
    });
    it("keeps a late accepted ID without caching or navigating to the old response", async () => {
        jobs = [];
        let complete!: (value: ReturnType<typeof reply>) => void;
        post = async () => new Promise(resolve => { complete = resolve; });
        const client = createTestQueryClient();
        renderUnwrapped(<QueryClientProvider client={client}><MemoryRouter><CampaignAnalysisJobs campaignId="campaign-1" /><Location /></MemoryRouter></QueryClientProvider>);
        await openCreate();
        fireEvent.click(screen.getByRole("button", { name: "Create analysis job" }));
        await waitFor(() => expect(writes()).toHaveLength(1));
        await act(async () => { setAPIToken("new-test-token"); complete(reply(jobFixture, 202)); });
        const open = await screen.findByRole("button", { name: "Open accepted job" });
        expect(screen.getByTestId("location")).toBeEmptyDOMElement();
        expect(client.getQueryData(analysisJobKeys.detail(jobFixture.job_id))).toBeUndefined();
        fireEvent.click(open);
        await waitFor(() => expect(screen.getByTestId("location")).toHaveTextContent("analysis_job=job-1"));
        expect(writes()).toHaveLength(1);
    });
    it("restores a durable job after remount with GET only and displays server counters", async () => {
        const view = show("?analysis_job=job-1"); await screen.findByTestId("job-count-total"); expect(screen.getByTestId("job-count-total")).toHaveTextContent("5"); expect(screen.getByTestId("job-count-succeeded")).toHaveTextContent("1");
        expect(await screen.findByRole("link", { name: "Analysis attempt-1" })).toHaveAttribute("href", "/ui/findings/finding-1?analysis_id=attempt-1"); expect(screen.getByText(/Unknown outcome: the provider call/)).toBeInTheDocument();
        view.unmount(); show("?analysis_job=job-1"); await screen.findByTestId("job-count-total"); expect(writes()).toHaveLength(0); expect(fetcher.mock.calls.every(([url]) => !String(url).includes("analysis-progress"))).toBe(true);
    });
    it.each(["completed", "partial", "failed", "cancelled", "interrupted"] as const)("shows %s as its own terminal outcome, independent of finding coverage", async status => {
        jobs = [terminal(status)]; show(); await screen.findByTestId("job-count-total"); expect(within(selected()).getByRole("heading", { level: 3 })).toHaveTextContent(status[0]!.toUpperCase() + status.slice(1)); expect(screen.queryByRole("button", { name: "Stop analysis job" })).not.toBeInTheDocument(); expect(writes()).toHaveLength(0);
    });
    it("shows a requested stop as active until the server returns a terminal status", async () => {
        post = async () => { jobs = [{ ...jobFixture, cancel_requested: true }]; return reply(jobs[0]); };
        show(); fireEvent.click(await screen.findByRole("button", { name: "Stop analysis job" }));
        await screen.findByText(/An in-flight model call may still be running/); expect(within(selected()).getByRole("heading", { level: 3 })).toHaveTextContent("Running"); expect(screen.getByRole("button", { name: "Stop requested" })).toBeDisabled(); expect(writes()).toHaveLength(1); expect(writes()[0]![0]).toContain("/job-1/cancel");
    });
    it("uses a fresh read after Stop and ignores an older poll", async () => {
        let completeOld!: (value: ReturnType<typeof reply>) => void;
        const old = new Promise<ReturnType<typeof reply>>(resolve => { completeOld = resolve; });
        let hold = false, oldSignal: AbortSignal | undefined;
        const normal = fetcher.getMockImplementation()!;
        fetcher.mockImplementation((url: string, init?: RequestInit) => {
            if (hold && url.endsWith("/analysis-jobs/job-1")) {
                hold = false;
                oldSignal = init?.signal ?? undefined;
                return old;
            }
            return normal(url, init);
        });
        post = async () => { jobs = [{ ...terminal("cancelled"), cancel_requested: true }]; return reply(jobFixture); };
        show();
        const stop = await screen.findByRole("button", { name: "Stop analysis job" });
        hold = true;
        fireEvent.click(screen.getByRole("button", { name: "Refresh selected job" }));
        await waitFor(() => expect(oldSignal).toBeDefined());
        fireEvent.click(stop);
        await waitFor(() => expect(within(selected()).getByRole("heading", { level: 3 })).toHaveTextContent("Cancelled"));
        expect(oldSignal?.aborted).toBe(true);
        await act(async () => completeOld(reply(jobFixture)));
        expect(within(selected()).getByRole("heading", { level: 3 })).toHaveTextContent("Cancelled");
    });
    it("keeps failed stop requests visible and permits an explicit repeat", async () => {
        post = async () => reply({ error: "CANCEL_FAILED", message: "Stop unavailable", request_id: "stop-request" }, 503);
        show(); fireEvent.click(await screen.findByRole("button", { name: "Stop analysis job" })); expect(await screen.findByRole("alert")).toHaveTextContent("stop-request"); expect(screen.getByRole("button", { name: "Stop analysis job" })).toBeEnabled(); expect(writes()).toHaveLength(1);
        fireEvent.click(screen.getByRole("button", { name: "Stop analysis job" })); await waitFor(() => expect(writes()).toHaveLength(2));
    });
    it("creates only on explicit submission and selects the returned job", async () => {
        jobs = []; post = async (_path, init) => { expect(JSON.parse(String(init.body))).toEqual({ mode: "missing" }); jobs = [jobFixture]; return reply(jobFixture, 202); };
        show(); await openCreate(); expect(writes()).toHaveLength(0); fireEvent.click(screen.getByRole("button", { name: "Create analysis job" }));
        await screen.findByTestId("job-count-total"); await waitFor(() => expect(screen.getByTestId("location")).toHaveTextContent("analysis_job=job-1")); expect(writes()).toHaveLength(1); expect(new Headers(writes()[0]![1].headers).get("Idempotency-Key")).toMatch(/^ffuuzz-[a-f0-9]{32}$/);
    });
    it("retains the same key and locked payload after uncertain creation without automatic retries", async () => {
        jobs = []; post = async () => { throw new TypeError("Network lost"); }; show(); await openCreate();
        const button = screen.getByRole("button", { name: "Create analysis job" }); fireEvent.click(button); fireEvent.click(button);
        await screen.findByRole("button", { name: "Retry same submission" }); expect(writes()).toHaveLength(1); expect(screen.getByLabelText("Analysis mode")).toBeDisabled(); expect(screen.getByLabelText("Finding IDs (optional)")).toBeDisabled();
        fireEvent.click(screen.getByRole("button", { name: "Retry same submission" })); await waitFor(() => expect(writes()).toHaveLength(2)); expectSameWrite();
        expect(screen.getByRole("button", { name: "Discard submission identity and edit" })).toBeDisabled(); expect(localStorage.length).toBe(0); expect(sessionStorage.length).toBe(0);
    });
    it("can recover an accepted job with the same key even when history now reports it active", async () => {
        jobs = []; let first = true; post = async () => { jobs = [jobFixture]; if (first) { first = false; throw new TypeError("Receipt lost"); } return reply(jobFixture, 202); };
        show(); await openCreate(); fireEvent.click(screen.getByRole("button", { name: "Create analysis job" })); const retry = await screen.findByRole("button", { name: "Retry same submission" }); await screen.findByRole("button", { name: "View active job" }); expect(retry).toBeEnabled(); fireEvent.click(retry); await waitFor(() => expect(screen.queryByRole("region", { name: "New analysis job" })).not.toBeInTheDocument()); expectSameWrite();
    });
    it("requires explicit authorization for reanalysis and preserves the UUID selection", async () => {
        jobs = []; post = async () => reply({ error: "TEST_REJECTED", message: "No provider connected", request_id: "new-job-422" }, 422);
        show(); await openCreate(); fireEvent.change(screen.getByLabelText("Analysis mode"), { target: { value: "reanalyze" } }); const button = screen.getByRole("button", { name: "Create analysis job" }); expect(button).toBeDisabled();
        const ids = ["11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"]; fireEvent.change(screen.getByLabelText("Finding IDs (optional)"), { target: { value: ids.join(",\n") } }); fireEvent.click(screen.getByRole("checkbox", { name: /I authorize new/ })); fireEvent.click(button);
        expect(await screen.findByRole("alert")).toHaveTextContent("new-job-422"); expect(JSON.parse(String(writes()[0]![1].body))).toEqual({ mode: "reanalyze", finding_ids: ids });
    });
    it.each(["not-a-uuid", "11111111-1111-4111-8111-111111111111 11111111-1111-4111-8111-111111111111"])("rejects invalid or duplicate ID selection %s", async value => {
        jobs = []; show(); await openCreate(); fireEvent.change(screen.getByLabelText("Finding IDs (optional)"), { target: { value } }); fireEvent.click(screen.getByRole("button", { name: "Create analysis job" })); await screen.findByRole("alert"); expect(writes()).toHaveLength(0);
    });
    it("rejects over 10,000 IDs without silently truncating or issuing a POST", async () => {
        jobs = []; show(); await openCreate(); fireEvent.change(screen.getByLabelText("Finding IDs (optional)"), { target: { value: Array(10_001).fill("11111111-1111-4111-8111-111111111111").join(" ") } }); fireEvent.click(screen.getByRole("button", { name: "Create analysis job" })); expect(await screen.findByRole("alert")).toHaveTextContent("No IDs have been truncated"); expect(writes()).toHaveLength(0);
    });
    it("requires permission for a new retry job and keeps the parent unchanged", async () => {
        jobs = [terminal()]; const parent = { ...jobs[0]! }; const next = { ...jobFixture, job_id: "retry-job", retry_of: "job-1" };
        post = async () => { jobs = [next, ...jobs]; return reply(next, 202); }; show(); fireEvent.click(await screen.findByText("Retry unsuccessful items")); const create = screen.getByRole("button", { name: "Create retry job" }); expect(create).toBeDisabled(); expect(writes()).toHaveLength(0);
        fireEvent.click(screen.getByRole("checkbox", { name: /I authorize repeated/ })); fireEvent.click(create); await waitFor(() => expect(screen.getByTestId("location")).toHaveTextContent("analysis_job=retry-job")); expect(writes()[0]![0]).toContain("/job-1/retry"); expect(jobs[1]).toEqual(parent); expect(within(selected()).getByRole("link", { name: "job-1" })).toBeInTheDocument();
    });
    it("retains retry identity after network error and does not automatically repeat calls", async () => {
        jobs = [terminal()]; post = async () => { throw new TypeError("Lost retry receipt"); }; show(); fireEvent.click(await screen.findByText("Retry unsuccessful items")); fireEvent.click(screen.getByRole("checkbox", { name: /I authorize repeated/ })); fireEvent.click(screen.getByRole("button", { name: "Create retry job" }));
        const retry = await screen.findByRole("button", { name: "Retry same retry request" }); expect(writes()).toHaveLength(1); fireEvent.click(retry); await waitFor(() => expect(writes()).toHaveLength(2)); expectSameWrite();
    });
    it("pages fixed-order items beyond 50 and history beyond 20", async () => {
        jobs = [terminal()]; historyPages = true; itemPages = true; show(); await screen.findByRole("link", { name: "Finding finding-50" });
        const itemRegion = screen.getByRole("region", { name: "Analysis job items" }); fireEvent.click(within(itemRegion).getByRole("button", { name: "Next" })); await within(itemRegion).findByRole("link", { name: "Finding finding-51" }); expect(within(itemRegion).queryByRole("link", { name: "Finding finding-1" })).not.toBeInTheDocument();
        fireEvent.click(within(saved()).getByRole("button", { name: "Next" })); await within(saved()).findByText("older-job"); expect(writes()).toHaveLength(0);
    });
    it("shows a missing selected job's code and request ID with an explicit refresh", async () => {
        show("?analysis_job=missing-job"); expect(await screen.findByRole("alert")).toHaveTextContent("job-404"); expect(screen.getByRole("button", { name: "Refresh selected job" })).toBeEnabled(); expect(writes()).toHaveLength(0);
    });
});

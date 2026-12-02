import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useLocation } from "react-router-dom";
import { act, fireEvent, render, screen, waitFor, within } from "@/test/test-utils";
import { CampaignLLMReports } from "@/components/CampaignLLMReports";
import { findingReportId, llmReportFixture, reportCampaignId as campaignId, reportId } from "@/test/llm-report-fixtures";
import type { LLMReport } from "@/types/llmReports";

const fetcher = vi.fn(), reply = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value });
let reports: LLMReport[], pageTwo: LLMReport[], readError: boolean;
let post: (path: string, init: RequestInit) => Promise<ReturnType<typeof reply>>;
const writes = () => fetcher.mock.calls.filter(([, init]) => init?.method === "POST");
function Location() { return <output data-testid="location">{useLocation().search}</output>; }
function show(query = "") { return render(<><CampaignLLMReports campaignId={campaignId} /><Location /></>, { initialEntries: [`/ui/campaigns/${campaignId}${query}`] }); }
const saved = () => screen.getByRole("region", { name: "Saved LLM reports" });
const selected = () => screen.getByRole("region", { name: "Selected LLM report" });
async function openCreate() { fireEvent.click(await screen.findByRole("button", { name: "New LLM report" })); }

// Model calls are controllable fixtures; history and details exercise the real hooks.
beforeEach(() => {
    reports = [{ ...llmReportFixture }]; pageTwo = []; readError = false;
    post = async () => reply({ error: "UNEXPECTED_WRITE", message: "Unexpected write", request_id: "unexpected-report-write" }, 500);
    fetcher.mockReset().mockImplementation(async (raw: string, init?: RequestInit) => {
        const url = new URL(raw, "https://local.test");
        if (init?.method === "POST") return post(url.pathname, init);
        if (readError) return reply({ error: "UNAVAILABLE", message: "Saved reports unavailable", request_id: "history-failed" }, 503);
        if (url.pathname.endsWith(`/campaigns/${campaignId}/llm-reports`)) {
            const rows = Number(url.searchParams.get("offset")) ? pageTwo : reports;
            return reply(rows.map(({ content: _content, ...report }) => report), rows.length ? 200 : 204);
        }
        const report = [...reports, ...pageTwo].find(row => url.pathname === `/api/v1/llm-reports/${row.report_id}`);
        return report ? reply(report) : reply({ error: "NOT_FOUND", message: "Report not found", request_id: "report-404" }, 404);
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());

describe("Explicit LLM report workflow", () => {
    it.each(["report-v1/", "report-v2/"])("reads %s provenance and inert saved content without generating or editing facts", async version => {
        reports = [{ ...llmReportFixture, prompt_version: version + "c".repeat(64), content: "<script>throw new Error('untrusted')</script>\nSaved finding facts." }];
        show(`?llm_report=${reportId}`);
        expect(await screen.findByRole("region", { name: "Report text" })).toHaveTextContent("Saved finding facts.");
        expect(selected()).toHaveTextContent(reports[0]!.prompt_version); expect(selected()).toHaveTextContent(reports[0]!.input_sha256);
        expect(selected().querySelector("script,textarea,[contenteditable=true]")).toBeNull(); expect(writes()).toHaveLength(0);
    });
    it("restores a saved report with GETs only after remount", async () => {
        const view = show(`?llm_report=${reportId}`); expect(await screen.findByRole("region", { name: "Report text" })).toHaveTextContent(llmReportFixture.content!);
        expect(selected()).toHaveTextContent("Advisory model output"); expect(selected()).toHaveTextContent(llmReportFixture.input_sha256);
        view.unmount(); show(`?llm_report=${reportId}`); await screen.findByRole("region", { name: "Report text" }); expect(writes()).toHaveLength(0);
    });
    it("opens and closes the form without a provider call", async () => {
        show(); await openCreate(); expect(screen.getByRole("button", { name: "Generate LLM report" })).toBeEnabled();
        fireEvent.click(screen.getByRole("button", { name: "Close report form" })); await openCreate(); expect(writes()).toHaveLength(0);
    });
    it("submits all findings as an empty object once, stores the report URL and prevents duplicate clicks", async () => {
        let finish!: (value: ReturnType<typeof reply>) => void;
        post = () => new Promise(resolve => { finish = resolve; }); show(); await openCreate();
        const button = screen.getByRole("button", { name: "Generate LLM report" }); fireEvent.click(button); fireEvent.click(button);
        await waitFor(() => expect(writes()).toHaveLength(1)); expect(writes()[0]![1].body).toBe("{}");
        expect(new Headers(writes()[0]![1].headers).get("Idempotency-Key")).toMatch(/^[A-Za-z0-9_.:-]{8,128}$/);
        const report = { ...llmReportFixture, report_id: "new-report", status: "queued" as const, content: undefined, finished_at: undefined }; reports.unshift(report); finish(reply(report, 202));
        await waitFor(() => expect(screen.getByTestId("location")).toHaveTextContent("llm_report=new-report"));
        expect(await within(selected()).findByRole("heading", { name: "Queued" })).toBeInTheDocument(); expect(writes()).toHaveLength(1);
    });
    it.each(["", "invalid", `${findingReportId},${findingReportId.toUpperCase()}`, Array.from({ length: 101 }, (_, i) => `30000000-0000-4000-8000-${String(i).padStart(12, "0")}`).join("\n")])("rejects an empty, invalid, duplicate or over-limit explicit selection", async ids => {
        show(); await openCreate(); fireEvent.change(screen.getByRole("combobox", { name: "Report scope" }), { target: { value: "selected" } });
        fireEvent.change(screen.getByRole("textbox", { name: "Finding IDs" }), { target: { value: ids } }); fireEvent.click(screen.getByRole("button", { name: "Generate LLM report" }));
        expect(await screen.findByRole("alert")).toHaveTextContent("1–100 distinct finding UUIDs"); expect(writes()).toHaveLength(0);
    });
    it("preserves every valid selected ID without broadening the scope", async () => {
        post = async () => reply(llmReportFixture, 202); show(); await openCreate();
        fireEvent.change(screen.getByRole("combobox", { name: "Report scope" }), { target: { value: "selected" } });
        fireEvent.change(screen.getByRole("textbox", { name: "Finding IDs" }), { target: { value: `${findingReportId.toUpperCase()},\n30000000-0000-4000-8000-000000000002` } });
        fireEvent.click(screen.getByRole("button", { name: "Generate LLM report" })); await waitFor(() => expect(writes()).toHaveLength(1));
        expect(JSON.parse(writes()[0]![1].body)).toEqual({ finding_ids: [findingReportId, "30000000-0000-4000-8000-000000000002"] });
    });
    it("keeps an unknown outcome across form closure and requires a successful explicit history refresh before a new key", async () => {
        post = async () => { throw new TypeError("Report receipt lost"); }; show(); await openCreate();
        fireEvent.click(screen.getByRole("button", { name: "Generate LLM report" }));
        const retry = await screen.findByRole("button", { name: "Start a new report request" }); expect(retry).toBeDisabled();
        expect(screen.getByRole("checkbox", { name: /I checked saved reports/ })).toBeDisabled();
        fireEvent.click(screen.getByRole("button", { name: "Close report form" })); await openCreate(); expect(retry).toBeDisabled(); expect(writes()).toHaveLength(1);
        readError = true; fireEvent.click(screen.getByRole("button", { name: "Refresh saved reports" }));
        await waitFor(() => expect(saved()).toHaveTextContent("history-failed")); expect(screen.getByRole("checkbox", { name: /I checked saved reports/ })).toBeDisabled();
        readError = false; fireEvent.click(screen.getByRole("button", { name: "Refresh saved reports" }));
        const acknowledge = screen.getByRole("checkbox", { name: /I checked saved reports/ }); await waitFor(() => expect(acknowledge).toBeEnabled());
        expect(retry).toBeDisabled(); fireEvent.click(acknowledge); fireEvent.click(retry);
        await waitFor(() => expect(writes()).toHaveLength(2));
        const keys = writes().map(([, init]) => new Headers(init.headers).get("Idempotency-Key")); expect(keys[1]).not.toBe(keys[0]); expect(writes()[1]![1].body).toBe(writes()[0]![1].body);
    });
    it("requires a new history check after another ambiguous delivery with the same key", async () => {
        post = async () => { throw new TypeError("Report receipt lost"); }; show(); await openCreate();
        fireEvent.click(screen.getByRole("button", { name: "Generate LLM report" }));
        const acknowledgement = () => screen.getByRole("checkbox", { name: /I checked saved reports/ });
        expect(await screen.findByRole("checkbox", { name: /I checked saved reports/ })).toBeDisabled();
        fireEvent.click(screen.getByRole("button", { name: "Refresh saved reports" }));
        await waitFor(() => expect(acknowledgement()).toBeEnabled());
        fireEvent.click(screen.getByRole("button", { name: "Retry the same report request" }));
        await waitFor(() => expect(writes()).toHaveLength(2));
        expect(await screen.findByRole("checkbox", { name: /I checked saved reports/ })).toBeDisabled();
        expect(screen.getByRole("button", { name: "Start a new report request" })).toBeDisabled();
        const keys = writes().map(([, init]) => new Headers(init.headers).get("Idempotency-Key"));
        expect(keys[1]).toBe(keys[0]);
        fireEvent.click(screen.getByRole("button", { name: "Refresh saved reports" }));
        await waitFor(() => expect(acknowledgement()).toBeEnabled());
        fireEvent.click(acknowledgement());
        fireEvent.click(screen.getByRole("button", { name: "Start a new report request" }));
        await waitFor(() => expect(writes()).toHaveLength(3));
        expect(new Headers(writes()[2]![1].headers).get("Idempotency-Key")).not.toBe(keys[0]);
    });
    it("keeps HTTP 499 uncertain and offers only a same-key retry before a new history check", async () => {
        post = async () => reply({ error: "CANCELED", message: "request canceled", request_id: "report-cancelled" }, 499);
        show(); await openCreate();
        fireEvent.click(screen.getByRole("button", { name: "Generate LLM report" }));
        expect(await screen.findByRole("button", { name: "Start a new report request" })).toBeDisabled();
        fireEvent.click(screen.getByRole("button", { name: "Retry the same report request" }));
        await waitFor(() => expect(writes()).toHaveLength(2));
        expect(new Headers(writes()[1]![1].headers).get("Idempotency-Key")).toBe(new Headers(writes()[0]![1].headers).get("Idempotency-Key"));
    });
    it.each([
        ["LLM_DISABLED", 503], ["LLM_REPORT_BUSY", 429], ["REPORT_SELECTION_TOO_LARGE", 422],
        ["EMPTY_SELECTION", 422], ["INVALID_SELECTION", 422], ["IDEMPOTENCY_CONFLICT", 409],
    ])("shows the %s rejection and request ID without hiding saved results", async (code, status) => {
        post = async () => reply({ error: code, message: `Report rejected: ${code}`, request_id: "report-write-42" }, status as number);
        show(); await openCreate(); fireEvent.click(screen.getByRole("button", { name: "Generate LLM report" }));
        expect(await screen.findByRole("alert")).toHaveTextContent(code as string); expect(screen.getByRole("alert")).toHaveTextContent("report-write-42");
        expect(await screen.findByRole("region", { name: "Report text" })).toHaveTextContent(llmReportFixture.content!); expect(writes()).toHaveLength(1);
        expect(screen.queryByRole("button", { name: "Start a new report request" })).not.toBeInTheDocument();
    });
    it.each(["succeeded", "failed", "cancelled", "interrupted"] as const)("shows %s as terminal and does not offer implicit generation or cancellation", async status => {
        reports = [{ ...llmReportFixture, status, content: status === "succeeded" ? "Saved text" : undefined, outcome_unknown: status === "interrupted", error_code: status === "failed" ? "LLM_REPORT_FAILED" : undefined }];
        show(); await within(await screen.findByRole("region", { name: "Selected LLM report" })).findByRole("heading", { name: status[0]!.toUpperCase() + status.slice(1) });
        expect(screen.queryByRole("button", { name: "Cancel LLM report" })).not.toBeInTheDocument();
        if (status === "interrupted") expect(selected()).toHaveTextContent("Unknown provider outcome");
        if (status === "failed") expect(selected()).toHaveTextContent("LLM_REPORT_FAILED"); expect(writes()).toHaveLength(0);
    });
    it("cancels only after an explicit click and shows the returned saved state", async () => {
        reports = [{ ...llmReportFixture, status: "running", content: undefined, finished_at: undefined }];
        post = async path => { expect(path).toBe(`/api/v1/llm-reports/${reportId}/cancel`); reports[0] = { ...reports[0]!, status: "cancelled", outcome_unknown: true }; return reply(reports[0]); };
        const view = show(); const cancel = await screen.findByRole("button", { name: "Cancel LLM report" }); expect(writes()).toHaveLength(0); fireEvent.click(cancel);
        await within(selected()).findByRole("heading", { name: "Cancelled" }); expect(writes()).toHaveLength(1); expect(selected()).toHaveTextContent("Unknown provider outcome"); view.unmount(); expect(writes()).toHaveLength(1);
    });
    it("does not cancel an active job on unmount", async () => {
        reports = [{ ...llmReportFixture, status: "queued", content: undefined }]; const view = show(); await screen.findByRole("button", { name: "Cancel LLM report" }); view.unmount(); expect(writes()).toHaveLength(0);
    });
    it("refreshes independently of a lost cancellation receipt and ignores its late response", async () => {
        reports = [{ ...llmReportFixture, status: "running", content: undefined, finished_at: undefined }];
        let deliver!: (value: ReturnType<typeof reply>) => void;
        post = () => new Promise(resolve => { deliver = resolve; });
        show();
        const cancel = await screen.findByRole("button", { name: "Cancel LLM report" });
        vi.useFakeTimers();
        try {
            await act(async () => { fireEvent.click(cancel); await vi.advanceTimersByTimeAsync(100); });
            const refresh = screen.getByRole("button", { name: "Refresh selected report" });
            expect(refresh).toBeEnabled();
            const reads = fetcher.mock.calls.length;
            await act(async () => { fireEvent.click(refresh); await vi.advanceTimersByTimeAsync(100); });
            expect(fetcher.mock.calls.length).toBeGreaterThan(reads);
            await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });
            expect(screen.getByRole("alert")).toHaveTextContent("Cancellation was not acknowledged.");
            expect(writes()[0]![1].signal.aborted).toBe(true);
            await act(async () => { deliver(reply({ ...reports[0], status: "cancelled" })); await vi.advanceTimersByTimeAsync(50); });
            expect(within(selected()).getByRole("heading", { name: "Running" })).toBeInTheDocument();
            expect(writes()).toHaveLength(1);
        } finally { vi.useRealTimers(); }
    });
    it("keeps hostile model text inert, including HTML, links, scripts and images", async () => {
        const content = '<script>window.reportAttack=1</script><img src="https://external.invalid/pixel">\n![image](https://external.invalid/pixel)\n[link](javascript:alert(1)) https://external.invalid';
        reports = [{ ...llmReportFixture, content }]; show(); const text = await screen.findByRole("region", { name: "Report text" });
        expect(text.querySelector("pre")?.textContent).toBe(content); expect(text.querySelectorAll("script,img,a,iframe,svg")).toHaveLength(0); expect(writes()).toHaveLength(0);
    });
    it("pages history beyond 50 without changing the selected saved report", async () => {
        reports = Array.from({ length: 50 }, (_, i) => ({ ...llmReportFixture, report_id: `report-${i}` })); pageTwo = [{ ...llmReportFixture, report_id: "older-report" }];
        show(); await within(saved()).findByText("report-49"); fireEvent.click(within(saved()).getByRole("button", { name: "Next" }));
        await within(saved()).findByText("older-report"); expect(within(saved()).queryByText("report-0")).not.toBeInTheDocument(); expect(selected()).toHaveTextContent("report-0");
        fireEvent.click(within(saved()).getByRole("button", { name: /Succeeded/ })); await waitFor(() => expect(screen.getByTestId("location")).toHaveTextContent("llm_report=older-report")); expect(writes()).toHaveLength(0);
    });
    it("keeps missing or foreign selected reports separate from campaign history", async () => {
        show("?llm_report=missing-report"); expect(await screen.findByRole("alert")).toHaveTextContent("report-404");
        expect(saved()).toHaveTextContent(reportId); expect(within(selected()).queryByRole("region", { name: "Report text" })).not.toBeInTheDocument(); expect(writes()).toHaveLength(0);
    });
});

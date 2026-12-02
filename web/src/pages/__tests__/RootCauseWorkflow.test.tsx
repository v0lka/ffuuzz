import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Route, Routes } from "react-router-dom";
import { fireEvent, render, screen, waitFor, within } from "@/test/test-utils";
import FindingDetailPage from "@/pages/FindingDetailPage";
import { AnalysisJobDetail } from "@/components/AnalysisJobDetail";
import { findingFixture, evidenceFixture } from "@/test/finding-fixtures";
import { analysisFixture, attemptFixture } from "@/test/assessment-fixtures";
import { jobFixture, jobItemFixture } from "@/test/analysis-job-fixtures";
import { hypothesisFixture, rootCauseAttemptFixture, rootCauseInputFixture, unknownRootCauseFixture } from "@/test/root-cause-fixtures";
import type { LLMAnalysis } from "@/types/api";
import type { FindingAnalysisAttempt } from "@/types/assessment";

const fetcher = vi.fn(), reply = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value, text: async () => JSON.stringify(value) });
let latest: LLMAnalysis, attempts: FindingAnalysisAttempt[], nextAnalysis: LLMAnalysis;
const writes = () => fetcher.mock.calls.filter(([, init]) => init?.method === "POST");
const detailReads = () => fetcher.mock.calls.filter(([raw]) => new URL(raw, "https://local.test").pathname.endsWith(`/analyses/${rootCauseAttemptFixture.id}`));
const formal = { ...findingFixture, severity: "HIGH", group_id: "formal-group-unchanged" };
function show(path = "/ui/findings/finding-1?tab=assessment") { return render(<Routes><Route path="findings/:id" element={<FindingDetailPage />} /><Route path="campaigns/:id" element={<AnalysisJobDetail id="job-1" campaignId="campaign-1" blocked={false} onSelect={() => {}} />} /></Routes>, { initialEntries: [path] }); }

// The same persisted analysis reaches latest views, exact-attempt links and batch history.
beforeEach(() => {
    latest = analysisFixture; attempts = [rootCauseAttemptFixture]; nextAnalysis = { ...analysisFixture, root_cause: hypothesisFixture };
    fetcher.mockReset().mockImplementation(async (raw: string, init?: RequestInit) => {
        const url = new URL(raw, "https://local.test"), route = url.pathname;
        if (init?.method === "POST" && route.endsWith("/analyze")) { latest = nextAnalysis; attempts = [{ ...attemptFixture, id: "new-single-attempt", analysis: latest }, ...attempts]; return reply(latest); }
        if (route === "/api/v1/findings/finding-1") return reply({ ...formal, llm_analysis: latest });
        if (route.endsWith("/evidence")) return reply({ ...evidenceFixture, candidate_response: { source: "artifact.current.response", exchange_index: 0, status: 500, duration_ms: 8, body: { state: "values_omitted", captured_bytes: 35, truncated: false, diagnostics: ["current-json-marker"] } } });
        if (route.endsWith("/analyses")) return reply(attempts);
        const attempt = attempts.find(row => route.endsWith(`/analyses/${row.id}`)); if (attempt) return reply({ ...attempt, input: rootCauseInputFixture });
        if (route === "/api/v1/analysis-jobs/job-1") return reply({ ...jobFixture, status: "completed", total: 1, queued: 0, running: 0, succeeded: 1, failed: 0 });
        if (route.endsWith("/job-1/items")) return reply([{ ...jobItemFixture, analysis_id: rootCauseAttemptFixture.id, status: "succeeded", error_code: undefined, outcome_unknown: false }]);
        return reply(undefined, 204);
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());

describe("Root-cause finding workflow", () => {
    it("preserves a legacy latest assessment and loads structured historical advice through reads only", async () => {
        show(); const latestView = await screen.findByRole("region", { name: "Latest saved model assessment" }); expect(latestView).toHaveTextContent("was not recorded");
        expect(fetcher.mock.calls.some(([raw]) => String(raw).includes("/analyses"))).toBe(false);
        fireEvent.click(screen.getByRole("button", { name: "Load analysis history" })); const attempt = await screen.findByRole("article", { name: `Analysis attempt ${rootCauseAttemptFixture.id}` });
        fireEvent.click(within(attempt).getByText("View saved assessment")); expect(within(attempt).getByRole("region", { name: "Advisory root cause" })).toHaveTextContent("Database error");
        expect(latestView).toHaveTextContent("was not recorded"); expect(detailReads()).toHaveLength(0); expect(writes()).toHaveLength(0);
    });
    it("shows a newly accepted single-analysis root cause after exactly one explicit model action", async () => {
        show(); await screen.findByRole("region", { name: "Latest saved model assessment" }); fireEvent.click(screen.getByRole("button", { name: "Reanalyze with configured LLM" }));
        await waitFor(() => expect(screen.getByRole("region", { name: "Latest saved model assessment" })).toHaveTextContent("Unverified hypothesis")); expect(writes()).toHaveLength(1);
        expect(writes()[0]![0]).toBe("/api/v1/findings/finding-1/analyze"); expect(screen.getByText("UNCONFIRMED")).toBeInTheDocument(); expect(screen.getByText("Formal severity: HIGH")).toBeInTheDocument(); expect(screen.getByText("Group: formal-group-unchanged")).toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Refresh analysis history" })); await waitFor(() => expect(screen.getByRole("button", { name: "Refresh analysis history" })).toBeEnabled()); expect(writes()).toHaveLength(1);
    });
    it("keeps an explicit unknown result distinct from a legacy missing field", async () => {
        latest = { ...analysisFixture, root_cause: unknownRootCauseFixture }; show(); const view = await screen.findByRole("region", { name: "Latest saved model assessment" });
        expect(view).toHaveTextContent("Insufficient evidence"); expect(view).toHaveTextContent("confidence (self-reported): 0%"); expect(view).not.toHaveTextContent("was not recorded"); expect(writes()).toHaveLength(0);
    });
    it("follows a batch item's exact analysis link and inspects its old input without replacing today's evidence", async () => {
        show("/ui/campaigns/campaign-1"); fireEvent.click(await screen.findByRole("link", { name: `Analysis ${rootCauseAttemptFixture.id}` }));
        const attempt = await screen.findByRole("article", { name: `Analysis attempt ${rootCauseAttemptFixture.id}` }); fireEvent.click(within(attempt).getByText("View saved assessment"));
        const cause = within(attempt).getByRole("region", { name: "Advisory root cause" }); expect(cause).toHaveTextContent("sqlstate"); expect(cause).toHaveTextContent(rootCauseAttemptFixture.input_sha256); expect(cause).not.toHaveTextContent("current-json-marker");
        fireEvent.click(screen.getByRole("tab", { name: "Evidence" }));
        const current = await screen.findByRole("region", { name: "Candidate response" }); expect(current).toHaveTextContent("current-json-marker"); expect(current).not.toHaveTextContent("sqlstate");
        expect(detailReads()).toHaveLength(1); fireEvent.click(screen.getByRole("tab", { name: "Assessment" })); await waitFor(() => expect(detailReads()).toHaveLength(2)); fireEvent.click(within(attempt).getByRole("button", { name: "View saved input" }));
        await waitFor(() => expect(within(attempt).getByRole("button", { name: "Download saved input (JSON)" })).toBeEnabled());
        const input = within(attempt).getByRole("region", { name: `Saved input for analysis ${rootCauseAttemptFixture.id}` }); expect(input).toHaveTextContent("sqlstate"); expect(input).not.toHaveTextContent("current-json-marker");
        fireEvent.click(screen.getByRole("tab", { name: "Evidence" }));
        const currentAgain = await screen.findByRole("region", { name: "Candidate response" });
        expect(currentAgain).toHaveTextContent("current-json-marker"); expect(currentAgain).not.toHaveTextContent("sqlstate"); expect(detailReads()).toHaveLength(3); expect(writes()).toHaveLength(0);
    });
    it("preserves safe rendering in historical AnalysisRun.analysis and after remount", async () => {
        const summary = '<script>window.ROOT_CAUSE_EXECUTED=true</script><img src="https://external.invalid/pixel">';
        attempts = [{ ...rootCauseAttemptFixture, analysis: { ...analysisFixture, root_cause: { ...hypothesisFixture, summary, evidence: [{ source: "file:///private/tmp/no-file", marker: "[url](javascript:alert(1))" }] } } }];
        const view = show(`/ui/findings/finding-1?analysis_id=${rootCauseAttemptFixture.id}`);
        const attempt = await screen.findByRole("article", { name: `Analysis attempt ${rootCauseAttemptFixture.id}` }); fireEvent.click(within(attempt).getByText("View saved assessment"));
        const cause = within(attempt).getByRole("region", { name: "Advisory root cause" }); expect(cause.textContent).toContain(summary); expect(cause.querySelectorAll("script,img,a,iframe")).toHaveLength(0);
        view.unmount(); show(`/ui/findings/finding-1?analysis_id=${rootCauseAttemptFixture.id}`); await screen.findByRole("article", { name: `Analysis attempt ${rootCauseAttemptFixture.id}` }); expect(writes()).toHaveLength(0);
    });
});

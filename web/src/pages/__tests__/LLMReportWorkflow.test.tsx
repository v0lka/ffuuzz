import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Route, Routes } from "react-router-dom";
import { fireEvent, render, screen } from "@/test/test-utils";
import CampaignDetailPage from "@/pages/CampaignDetailPage";
import { defaultCampaignConfig } from "@/components/CampaignConfigForm";
import { llmReportFixture as report, reportCampaignId as campaignId, reportId } from "@/test/llm-report-fixtures";

const fetcher = vi.fn(), reply = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value });
function show(query = "") { return render(<Routes><Route path="campaigns/:id" element={<CampaignDetailPage />} /></Routes>, { initialEntries: [`/ui/campaigns/${campaignId}${query}`] }); }

// Exercise the actual campaign route and lazy panel while keeping data deterministic.
beforeEach(() => {
    fetcher.mockReset().mockImplementation(async (raw: string) => {
        const url = new URL(raw, "https://local.test");
        if (url.pathname === `/api/v1/campaigns/${campaignId}`) return reply({ id: campaignId, name: "Report campaign", status: "FINISHED", recording_ids: [], created_at: report.created_at, updated_at: report.updated_at });
        if (url.pathname.endsWith("/config")) return reply(defaultCampaignConfig);
        if (url.pathname.endsWith("/stats")) return reply({ campaign_id: campaignId, tests_total: 0, tests_per_sec: 0, findings_total: 2, timeouts: 0, server_errors: 2, latency_regressions: 0, regex_matches: 0 });
        if (url.pathname.endsWith("/findings") || url.pathname.endsWith("/analysis-jobs")) return reply(undefined, 204);
        if (url.pathname.endsWith(`/campaigns/${campaignId}/llm-reports`)) return reply([report]);
        if (url.pathname === `/api/v1/llm-reports/${reportId}`) return reply(report);
        return reply({ error: "NOT_FOUND", message: "Report not found", request_id: "report-route-404" }, 404);
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());

describe("Campaign advisory report routing", () => {
    it("loads report history only when the tab is explicitly opened", async () => {
        show(); await screen.findByRole("heading", { name: "Report campaign" }); expect(fetcher.mock.calls.some(([url]) => String(url).includes("llm-reports"))).toBe(false);
        fireEvent.click(screen.getByRole("tab", { name: "Reports" })); await screen.findByRole("region", { name: "Report text" });
        expect(fetcher.mock.calls.every(([, init]) => !init?.method || init.method === "GET")).toBe(true);
        expect(screen.getByRole("button", { name: /Export report/ })).toBeInTheDocument();
    });
    it("opens the saved report tab on a cold URL without generating anything", async () => {
        show(`?llm_report=${reportId}`); await screen.findByRole("region", { name: "Report text" });
        expect(screen.getByRole("tab", { name: "Reports" })).toHaveAttribute("aria-selected", "true");
        expect(screen.getByRole("region", { name: "Selected LLM report" })).toHaveTextContent(reportId);
        expect(fetcher.mock.calls.every(([, init]) => !init?.method || init.method === "GET")).toBe(true);
    });
});

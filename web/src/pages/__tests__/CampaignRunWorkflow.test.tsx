import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Routes, Route } from "react-router-dom";
import { render, screen, fireEvent, within } from "@/test/test-utils";
import FindingDetailPage from "@/pages/FindingDetailPage";
import CampaignDetailPage from "@/pages/CampaignDetailPage";
import { campaignRunFixture as run, reproductionFixture } from "@/test/campaign-run-fixtures";
import { campaignFixture, statsFixture } from "@/test/api-fixtures";
import { findingFixture, evidenceFixture } from "@/test/finding-fixtures";
import { defaultCampaignConfig } from "@/utils/campaignConfig";

const fetcher = vi.fn(), reply = (value: unknown, status = 200) => new Response(status === 204 ? null : JSON.stringify(value), { status });
function show(path = "/findings/finding-1") {
    return render(<Routes><Route path="/findings/:id" element={<FindingDetailPage />} /><Route path="/campaigns/:id" element={<CampaignDetailPage />} /></Routes>, { initialEntries: [`/ui${path}`] });
}
beforeEach(() => {
    fetcher.mockReset().mockImplementation(async (url: string) => {
        if (url === "/api/v1/findings/finding-1") return reply({ ...findingFixture, run_id: run.id, reproduce_attempt_id: "attempt-1", reproduce_status: "INCONCLUSIVE", reproduce_result: reproductionFixture });
        if (url.endsWith("/evidence")) return reply(evidenceFixture);
        if (url.includes("/analyses?")) return reply(undefined, 204);
        if (url === "/api/v1/campaigns/campaign-1") return reply({ ...campaignFixture, status: "FINISHED", active_run_id: run.id });
        if (url.endsWith("/config")) return reply(defaultCampaignConfig);
        if (url.endsWith("/stats")) return reply({ ...statsFixture, status: "FINISHED", run_id: run.id, tests_total: 524 });
        if (url.includes("/runs?")) return reply([run]);
        if (url.endsWith(`/runs/${run.id}`)) return reply(run);
        if (url.includes("/findings?") || url.includes("/analysis-jobs?")) return reply(undefined, 204);
        throw new Error(`Unexpected read ${url}`);
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());

describe("finding to campaign run navigation", () => {
    it("keeps the formal finding status and opens its exact run with read-only navigation", async () => {
        show("/findings/finding-1?tab=reproduction");
        const attempt = await screen.findByRole("region", { name: "Last reproduction attempt" });
        expect(within(attempt).getByRole("status")).toHaveTextContent("Inconclusive");
        expect(screen.getByText("UNCONFIRMED")).toBeInTheDocument();
        fireEvent.click(screen.getByRole("tab", { name: "History" }));
        const link = screen.getByRole("link", { name: run.id }); expect(link).toHaveAttribute("href", "/ui/campaigns/campaign-1?campaign_run=run-1");
        fireEvent.click(link); expect(await screen.findByText(run.seed)).toBeInTheDocument();
        expect(screen.getByRole("tab", { name: "Runs" })).toHaveAttribute("aria-selected", "true");
        expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
    it("labels cumulative statistics without loading run history before its tab opens", async () => {
        show("/campaigns/campaign-1"); await screen.findByRole("heading", { name: campaignFixture.name });
        expect(fetcher.mock.calls.some(([url]) => String(url).includes("/runs"))).toBe(false);
        const activity = screen.getByRole("region", { name: "Campaign activity" });
        expect(await within(activity).findByText("Campaign checks across all runs")).toBeVisible();
        expect(within(activity).getByText("524")).toBeVisible();
        expect(within(activity).getByText("Campaign findings")).toBeVisible();
        fireEvent.click(screen.getByRole("tab", { name: "Runs" })); expect(await screen.findByText(run.seed)).toBeInTheDocument();
    });
});

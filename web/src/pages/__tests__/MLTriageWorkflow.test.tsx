import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Link, Route, Routes, useLocation } from "react-router-dom";
import { fireEvent, render, screen } from "@/test/test-utils";
import { CampaignMLTriage } from "@/components/CampaignMLTriage";
import { MLTriageRunDetails } from "@/components/MLTriageRun";
import CampaignDetailPage from "@/pages/CampaignDetailPage";
import { defaultCampaignConfig } from "@/components/CampaignConfigForm";
import { triageCampaignID as campaign, triageFindingID as finding, triageItemFixture, triageModelFixture, triageModelID as model, triageRunFixture, triageRunID as run } from "@/test/ml-triage-fixtures";

const fetcher = vi.fn(), reply = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value });
const root = `/api/v1/campaigns/${campaign}/ml-triage`;
function response(raw: string, init?: RequestInit) {
    const url = new URL(raw, "https://local.test");
    if (url.pathname === `${root}/models`) return reply(init?.method === "POST" ? triageModelFixture : [triageModelFixture], init?.method === "POST" ? 201 : 200);
    if (url.pathname === `${root}/runs`) return reply(init?.method === "POST" ? triageRunFixture : [triageRunFixture], init?.method === "POST" ? 201 : 200);
    if (url.pathname === `/api/v1/ml-triage/models/${model}`) return reply(triageModelFixture);
    if (url.pathname === `/api/v1/ml-triage/runs/${run}`) return reply(triageRunFixture);
    if (url.pathname === `/api/v1/ml-triage/runs/${run}/items`) return reply([triageItemFixture, { finding_id: "unscored-finding", state: "excluded", reason_code: "FEATURES_UNAVAILABLE", training_member: false, cluster_state: "disabled" }]);
    if (url.pathname === `/api/v1/campaigns/${campaign}`) return reply({ id: campaign, name: "Human triage campaign", status: "FINISHED", recording_ids: [], created_at: "2026-10-18T08:00:00Z", updated_at: "2026-10-18T08:00:00Z" });
    if (url.pathname.endsWith("/config")) return reply(defaultCampaignConfig);
    if (url.pathname.endsWith("/stats")) return reply({ campaign_id: campaign, tests_total: 0, tests_per_sec: 0, findings_total: 2, timeouts: 0, server_errors: 2, latency_regressions: 0, regex_matches: 0 });
    if (url.pathname.endsWith("/findings") || url.pathname.endsWith("/analysis-jobs")) return reply(undefined, 204);
    return reply({ error: "NOT_FOUND", message: "Saved receipt not found", request_id: "triage-404" }, 404);
}
function Finding() { const location = useLocation(); return <><h1>Finding detail</h1><Link to={(location.state as { from: string }).from}>Back to saved ML advice</Link></>; }
function show(query = "", page = false) { return render(<Routes><Route path="campaigns/:id" element={page ? <CampaignDetailPage /> : <CampaignMLTriage campaignId={campaign} />} /><Route path="findings/:id" element={<Finding />} /></Routes>, { initialEntries: [`/ui/campaigns/${campaign}${query}`] }); }
const posts = () => fetcher.mock.calls.filter(([, init]) => init?.method === "POST");
beforeEach(() => { fetcher.mockReset().mockImplementation(async (raw, init) => response(raw, init)); vi.stubGlobal("fetch", fetcher); });
afterEach(() => vi.unstubAllGlobals());

describe("Human-trained ML triage workflow", () => {
    it("restores saved advice from a cold campaign URL and returns from a finding without computing", async () => {
        show(`?ml_triage_model=${model}&ml_triage_run=${run}`, true);
        await screen.findByText("Uncalibrated FP score: 0"); expect(screen.getByRole("tab", { name: "Analysis" })).toHaveAttribute("aria-selected", "true");
        expect(screen.getByRole("link", { name: "All findings remain available" })).toHaveAttribute("href", "/ui/findings");
        expect(screen.getByRole("link", { name: "Finding unscored-finding" })).toBeVisible();
        fireEvent.click(screen.getByRole("link", { name: `Finding ${finding}` })); await screen.findByRole("heading", { name: "Finding detail" }); fireEvent.click(screen.getByRole("link", { name: "Back to saved ML advice" })); await screen.findByText("Uncalibrated FP score: 0"); expect(posts()).toHaveLength(0);
    });
    it("keeps ML creation and list queries absent on an ordinary campaign URL", async () => {
        show("", true); await screen.findByRole("heading", { name: "Human triage campaign" });
        expect(screen.queryByRole("tab", { name: "ML triage" })).toBeNull(); expect(screen.queryByRole("tab", { name: "Response clusters" })).toBeNull();
        expect(screen.queryByRole("button", { name: /Train|ML triage run/ })).toBeNull();
        expect(fetcher.mock.calls.some(([url]) => String(url).includes("ml-triage") || String(url).includes("/ml/capabilities"))).toBe(false);
    });
    it("a historical ML panel without a selected identity performs no requests", () => {
        show(); expect(screen.getByText(/ML triage is paused/)).toBeInTheDocument(); expect(fetcher).not.toHaveBeenCalled();
    });
    it("keeps DBSCAN cluster zero, noise and unavailable reasons distinct", async () => {
        fetcher.mockImplementation(async (raw, init) => String(raw).includes(`${run}/items`) ? reply([{ ...triageItemFixture, cluster_state: "clustered", cluster_id: 0, cluster_core: false }, { ...triageItemFixture, finding_id: "noise", cluster_state: "noise", cluster_id: -1, cluster_core: false }]) : String(raw).endsWith(`/runs/${run}`) ? reply({ ...triageRunFixture, clustering_state: "unavailable", clustering_reason: "EMBEDDINGS_DISABLED" }) : response(raw, init));
        show(`?ml_triage_run=${run}`); await screen.findByText("DBSCAN: clustered — cluster 0 · core: no"); expect(screen.getByText("DBSCAN: noise — noise (−1) · core: no")).toBeVisible(); expect(screen.getByText(/Clustering was requested but unavailable/)).toBeVisible(); expect(screen.getByText("EMBEDDINGS_DISABLED")).toBeVisible(); expect(posts()).toHaveLength(0);
    });
    it("loads subsequent saved items without losing unscored rows or executing a new run", async () => {
        fetcher.mockImplementation(async (raw, init) => String(raw).includes(`${run}/items`) ? reply(new URL(raw, "https://local.test").searchParams.get("offset") === "50" ? [{ finding_id: "last-unscored", state: "excluded", training_member: false, cluster_state: "disabled" }] : Array.from({ length: 50 }, (_, i) => ({ ...triageItemFixture, finding_id: `finding-${i}`, rank: i + 1 }))) : String(raw).endsWith(`/runs/${run}`) ? reply({ ...triageRunFixture, selected: 51, scored: 50, excluded: 1 }) : response(raw, init));
        render(<MLTriageRunDetails id={run} campaignId={campaign} />, { initialEntries: ["/ui"] }); await screen.findByRole("link", { name: "Finding finding-49" }); fireEvent.click(screen.getByRole("button", { name: "Next" })); await screen.findByRole("link", { name: "Finding last-unscored" }); expect(screen.getByRole("button", { name: "Next" })).toBeDisabled(); expect(posts()).toHaveLength(0);
    });
    it("blocks a foreign model and never reads items for a foreign run", async () => {
        fetcher.mockImplementation(async (raw, init) => String(raw).endsWith(`/models/${model}`) ? reply({ ...triageModelFixture, campaign_id: "foreign" }) : String(raw).endsWith(`/runs/${run}`) ? reply({ ...triageRunFixture, campaign_id: "foreign" }) : response(raw, init));
        show(`?ml_triage_model=${model}&ml_triage_run=${run}`); await screen.findByText(/This model belongs to another campaign/); await screen.findByText(/This ML triage run belongs to another campaign/); expect(screen.queryByRole("button", { name: "New ML triage run" })).not.toBeInTheDocument(); expect(fetcher.mock.calls.some(([url]) => String(url).includes(`${run}/items`))).toBe(false); expect(posts()).toHaveLength(0);
    });
});

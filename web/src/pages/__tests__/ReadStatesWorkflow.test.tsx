import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useQueryClient, type QueryClient, type QueryKey } from "@tanstack/react-query";
import { Route, Routes } from "react-router-dom";
import { act, fireEvent, render, screen, waitFor } from "@/test/test-utils";
import CampaignDetailPage from "../CampaignDetailPage";
import DashboardPage from "../DashboardPage";
import { campaignFixture, statsFixture } from "@/test/api-fixtures";
import { findingFixture } from "@/test/finding-fixtures";
import { defaultCampaignConfig } from "@/utils/campaignConfig";
import { queryKeys } from "@/hooks/queries";

// These independent panels are outside the page-read scenarios under test.
vi.mock("@/components/CampaignAnalysisJobs", () => ({ CampaignAnalysisJobs: () => null }));
vi.mock("@/components/DashboardVisualization", () => ({ DashboardVisualization: () => null }));

const fetcher = vi.fn();
const reply = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
const failed = (id: string) => reply({ error: "READ_FAILED", message: "Read unavailable", request_id: id }, 503);
const base = "/api/v1/campaigns/campaign-1";
const findingsKey = queryKeys.campaigns.findings("campaign-1", { limit: 20, offset: 0 });
const activeKey = queryKeys.campaigns.list({ status: "RUNNING", limit: 10 });
const recentKey = queryKeys.findings.list({ limit: 10 });
type Respond = (url: URL) => Response | Promise<Response>;
let handlers: Map<string, Respond>;
let client: QueryClient;
function CaptureClient() { client = useQueryClient(); return null; }
function showCampaign() {
    return render(<><CaptureClient /><Routes><Route path="/campaigns/:id" element={<CampaignDetailPage />} /></Routes></>, { initialEntries: ["/ui/campaigns/campaign-1"] });
}
function showDashboard() { return render(<><CaptureClient /><DashboardPage /></>, { initialEntries: ["/ui"] }); }
async function refresh(key: QueryKey) { await act(async () => { await client.refetchQueries({ queryKey: key, exact: true }); }); }
async function success(key: QueryKey) { await waitFor(() => expect(client.getQueryState(key)?.status).toBe("success")); }

beforeEach(() => {
    handlers = new Map([
        ["/healthz", () => reply({ status: "ok", db: "ok", time: campaignFixture.created_at })],
        ["/api/v1/dashboard/summary", () => reply({ recordings: 3, campaigns: 4, active_campaigns: 1, findings: 1 })],
        ["/api/v1/campaigns", () => reply([{ ...campaignFixture, name: "Active campaign" }])],
        ["/api/v1/findings", () => reply([findingFixture])],
        [base, () => reply({ ...campaignFixture, status: "CREATED" })],
        [`${base}/stats`, () => reply({ ...statsFixture, status: "CREATED" })],
        [`${base}/config`, () => reply(defaultCampaignConfig)],
        [`${base}/findings`, () => reply([findingFixture])],
    ]);
    fetcher.mockReset().mockImplementation(async (raw: string) => {
        const url = new URL(raw, "https://local.test"), respond = handlers.get(url.pathname);
        if (!respond) throw new Error(`Unexpected read ${raw}`);
        return respond(url);
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());

// A transport failure and an authoritative missing entity require different recovery messages.
describe("campaign read states", () => {
    it("distinguishes a real 404 and can retry the missing campaign", async () => {
        const healthy = handlers.get(base)!;
        handlers.set(base, () => reply({ error: "NOT_FOUND", message: "Missing", request_id: "campaign-404" }, 404));
        showCampaign();
        expect(await screen.findByText("Campaign not found")).toBeInTheDocument();
        expect(screen.getByRole("alert")).toHaveTextContent("campaign-404");
        expect(screen.queryByRole("heading", { name: "Campaign" })).not.toBeInTheDocument();
        handlers.set(base, healthy); fireEvent.click(screen.getByRole("button", { name: "Retry campaign" }));
        expect(await screen.findByRole("heading", { name: "Campaign" })).toBeInTheDocument();
    });
    it.each([503, 204])("reports HTTP %s as a read failure rather than a missing campaign", async status => {
        const healthy = handlers.get(base)!;
        handlers.set(base, () => status === 204 ? new Response(null, { status }) : failed("campaign-read"));
        showCampaign();
        expect(await screen.findByRole("alert")).toHaveTextContent("Could not load campaign");
        expect(screen.queryByText("Campaign not found")).not.toBeInTheDocument();
        handlers.set(base, healthy); fireEvent.click(screen.getByRole("button", { name: "Retry campaign" }));
        expect(await screen.findByRole("heading", { name: "Campaign" })).toBeInTheDocument();
    });
    it.each([503, 404])("handles a cached campaign after an HTTP %s refresh failure", async status => {
        showCampaign(); await screen.findByRole("heading", { name: "Campaign" });
        handlers.set(base, () => reply({ error: status === 404 ? "NOT_FOUND" : "READ_FAILED", message: "Unavailable", request_id: "campaign-refresh" }, status));
        await refresh(queryKeys.campaigns.detail("campaign-1"));
        if (status === 404) {
            expect(await screen.findByText("Campaign not found")).toBeInTheDocument();
            expect(screen.queryByRole("heading", { name: "Campaign" })).not.toBeInTheDocument();
        } else {
            expect(screen.getByRole("heading", { name: "Campaign" })).toBeInTheDocument();
            expect(await screen.findByRole("alert")).toHaveTextContent("showing the last available campaign");
        }
    });
    it("keeps a failed findings read separate from an empty HTTP 204 page", async () => {
        handlers.set(`${base}/findings`, () => failed("findings-read"));
        showCampaign(); await screen.findByRole("heading", { name: "Campaign" });
        expect(await screen.findByRole("alert")).toHaveTextContent("Could not load findings");
        expect(screen.queryByText("No findings yet")).not.toBeInTheDocument();
        handlers.set(`${base}/findings`, () => new Response(null, { status: 204 }));
        fireEvent.click(screen.getByRole("button", { name: "Retry findings" }));
        expect(await screen.findByText("No findings yet")).toBeInTheDocument();
        expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    });
    it("retains cached findings during a failed refresh and restores pagination after retry", async () => {
        let unavailable = false;
        handlers.set(`${base}/findings`, url => unavailable ? failed("findings-refresh") : reply(url.searchParams.get("offset") === "20"
            ? [{ ...findingFixture, endpoint: "/page-two" }]
            : Array.from({ length: 20 }, (_, index) => ({ ...findingFixture, id: `finding-${index}`, endpoint: `/page-one/${index}` }))));
        showCampaign(); await screen.findByText("/page-one/0");
        unavailable = true; await refresh(findingsKey);
        expect(await screen.findByRole("alert")).toHaveTextContent("showing the last available findings");
        expect(screen.getByText("/page-one/0")).toBeInTheDocument();
        expect(screen.queryByText("No findings yet")).not.toBeInTheDocument();
        expect(screen.getByRole("button", { name: /next/i })).toBeDisabled();
        unavailable = false; fireEvent.click(screen.getByRole("button", { name: "Retry findings" }));
        await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
        fireEvent.click(screen.getByRole("button", { name: /next/i }));
        expect(await screen.findByText("/page-two")).toBeInTheDocument();
        expect(screen.getByRole("button", { name: /prev/i })).toBeEnabled();
    });
    it.each(["configuration", "statistics"] as const)("can recover an initial %s read failure", async kind => {
        const path = `${base}/${kind === "configuration" ? "config" : "stats"}`, healthy = handlers.get(path)!;
        const key = kind === "configuration" ? queryKeys.campaigns.config("campaign-1") : queryKeys.campaigns.stats("campaign-1");
        handlers.set(path, () => failed(`${kind}-read`));
        showCampaign(); await screen.findByRole("heading", { name: "Campaign" });
        if (kind === "configuration") fireEvent.click(screen.getByRole("tab", { name: "Parameters" }));
        expect(await screen.findByRole("alert")).toHaveTextContent(`Could not load ${kind}`);
        expect(screen.queryByText("Config not available")).not.toBeInTheDocument();
        handlers.set(path, healthy); fireEvent.click(screen.getByRole("button", { name: `Retry ${kind}` }));
        await success(key);
        await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    });
    it.each(["configuration", "statistics"] as const)("identifies stale cached %s after a failed refresh", async kind => {
        const path = `${base}/${kind === "configuration" ? "config" : "stats"}`;
        const key = kind === "configuration" ? queryKeys.campaigns.config("campaign-1") : queryKeys.campaigns.stats("campaign-1");
        showCampaign(); await screen.findByRole("heading", { name: "Campaign" }); await success(key);
        if (kind === "configuration") fireEvent.click(screen.getByRole("tab", { name: "Parameters" }));
        handlers.set(path, () => failed(`${kind}-refresh`)); await refresh(key);
        expect(await screen.findByRole("alert")).toHaveTextContent(`showing the last available ${kind}`);
        expect(client.getQueryData(key)).toBeDefined();
    });
});

// Each dashboard request has its own loading, empty, failed and cached-data states.
describe("dashboard read states", () => {
    it("waits for list reads before displaying empty states", async () => {
        let campaigns!: (value: Response) => void, findings!: (value: Response) => void;
        handlers.set("/api/v1/campaigns", () => new Promise(resolve => { campaigns = resolve; }));
        handlers.set("/api/v1/findings", () => new Promise(resolve => { findings = resolve; }));
        showDashboard(); await screen.findByRole("heading", { name: "Overview" });
        expect(screen.getByText("Loading active campaigns…")).toBeInTheDocument();
        expect(screen.getByText("Loading recent findings…")).toBeInTheDocument();
        expect(screen.queryByText("No active campaigns")).not.toBeInTheDocument();
        expect(screen.queryByText("No findings yet")).not.toBeInTheDocument();
        await act(async () => { campaigns(new Response(null, { status: 204 })); findings(new Response(null, { status: 204 })); });
        expect(await screen.findByText("No active campaigns")).toBeInTheDocument();
        expect(screen.getByText("No findings yet")).toBeInTheDocument();
    });
    it("shows independent failures and retries totals and both lists", async () => {
        const healthyTotals = handlers.get("/api/v1/dashboard/summary")!;
        for (const path of ["/api/v1/dashboard/summary", "/api/v1/campaigns", "/api/v1/findings"]) handlers.set(path, () => failed(path));
        showDashboard(); await waitFor(() => expect(screen.getAllByRole("alert")).toHaveLength(3));
        expect(screen.queryByText("No active campaigns")).not.toBeInTheDocument();
        expect(screen.queryByText("No findings yet")).not.toBeInTheDocument();
        handlers.set("/api/v1/dashboard/summary", healthyTotals);
        handlers.set("/api/v1/campaigns", () => new Response(null, { status: 204 }));
        handlers.set("/api/v1/findings", () => new Response(null, { status: 204 }));
        for (const name of ["Retry totals", "Retry active campaigns", "Retry recent findings"]) fireEvent.click(screen.getByRole("button", { name }));
        await waitFor(() => expect(screen.queryAllByRole("alert")).toHaveLength(0));
        expect(screen.getByText("No active campaigns")).toBeInTheDocument();
        expect(screen.getByText("No findings yet")).toBeInTheDocument();
    });
    it("retains cached rows and marks all failed refreshes until recovery", async () => {
        const healthy = new Map(handlers);
        showDashboard(); await screen.findByText("Active campaign"); await screen.findByText(findingFixture.endpoint!); await success(["dashboard", "summary"]);
        for (const path of ["/api/v1/dashboard/summary", "/api/v1/campaigns", "/api/v1/findings"]) handlers.set(path, () => failed(path));
        await act(async () => { await Promise.all([["dashboard", "summary"], activeKey, recentKey].map(queryKey => client.refetchQueries({ queryKey, exact: true }))); });
        await waitFor(() => expect(screen.getAllByRole("alert")).toHaveLength(3));
        expect(screen.getByText("Active campaign")).toBeInTheDocument(); expect(screen.getByText(findingFixture.endpoint!)).toBeInTheDocument();
        for (const alert of screen.getAllByRole("alert")) expect(alert).toHaveTextContent("showing the last available");
        handlers = healthy;
        for (const name of ["Retry totals", "Retry active campaigns", "Retry recent findings"]) fireEvent.click(screen.getByRole("button", { name }));
        await waitFor(() => expect(screen.queryAllByRole("alert")).toHaveLength(0));
    });
    it("can recover health independently from the visible dashboard data", async () => {
        const healthy = handlers.get("/healthz")!;
        handlers.set("/healthz", () => failed("health-read")); showDashboard();
        expect(await screen.findByRole("alert")).toHaveTextContent("Could not read service health");
        expect(await screen.findByText("Active campaign")).toBeInTheDocument();
        handlers.set("/healthz", healthy); fireEvent.click(screen.getByRole("button", { name: "Retry service health" }));
        await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    });
});

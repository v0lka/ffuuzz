import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useLocation } from "react-router-dom";
import { render, screen, fireEvent, within } from "@/test/test-utils";
import { CampaignResponseClusters } from "@/components/CampaignResponseClusters";
import { insufficientClusterRun, responseClusterItem, responseClusterRun } from "@/test/response-cluster-fixtures";
import type { ResponseClusterItem, ResponseClusterRun } from "@/types/responseClusters";

const fetcher = vi.fn(); const reply = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value });
let runs: ResponseClusterRun[], items: ResponseClusterItem[], historyPaged: boolean, itemsPaged: boolean;
let write: (init: RequestInit) => Promise<ReturnType<typeof reply>>;
const writes = () => fetcher.mock.calls.filter(([, init]) => init?.method === "POST");
function Location() { return <output data-testid="location">{useLocation().search}</output>; }
function show(query = "?response_cluster=cluster-run-1") { return render(<><CampaignResponseClusters campaignId="campaign-1" /><Location /></>, { initialEntries: [`/ui/campaigns/campaign-1${query}`] }); }
const detail = () => screen.getByRole("region", { name: "Selected response cluster run" });
beforeEach(() => {
    runs = [responseClusterRun]; items = [responseClusterItem]; historyPaged = false; itemsPaged = false;
    write = async () => { runs = [{ ...responseClusterRun, run_id: "new-cluster-run" }, ...runs]; return reply(runs[0], 201); };
    fetcher.mockReset().mockImplementation(async (raw: string, init?: RequestInit) => {
        const url = new URL(raw, "https://local.test"), offset = Number(url.searchParams.get("offset"));
        if (init?.method === "POST") return write(init);
        if (url.pathname === "/api/v1/campaigns/campaign-1/response-clusters") return reply(historyPaged ? offset === 0 ? Array.from({ length: 20 }, (_, i) => ({ ...responseClusterRun, run_id: `cluster-run-${i + 1}` })) : [{ ...responseClusterRun, run_id: "old-cluster-run" }] : runs, !historyPaged && !runs.length ? 204 : 200);
        if (url.pathname.endsWith("/items")) return reply(itemsPaged ? offset === 0 ? Array.from({ length: 50 }, (_, i) => ({ ...responseClusterItem, finding_id: `finding-${i + 1}` })) : [{ ...responseClusterItem, finding_id: "finding-51" }] : items, !itemsPaged && !items.length ? 204 : 200);
        const selected = runs.find(run => url.pathname.endsWith("/" + run.run_id)) ?? (url.pathname.endsWith("/old-cluster-run") ? { ...responseClusterRun, run_id: "old-cluster-run" } : undefined);
        return selected ? reply(selected) : reply({ error: "NOT_FOUND", message: "Cluster run not found", request_id: "cluster-404" }, 404);
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());

describe("Local campaign response clustering", () => {
    it("reads saved history, restores URL selection after remount and never launches a calculation", async () => {
        const view = show("?response_cluster=cluster-run-1"); await screen.findByTestId("cluster-count-selected"); expect(screen.getByTestId("cluster-count-selected")).toHaveTextContent("5"); expect(screen.getByTestId("cluster-count-excluded")).toHaveTextContent("2");
        expect(screen.getByText(/Rarity inside this cohort does not prove a vulnerability/)).toBeInTheDocument(); expect(screen.getByText(/LLM configuration, providers and HTTP replay are not used/)).toBeInTheDocument(); view.unmount(); show("?response_cluster=cluster-run-1"); await screen.findByTestId("cluster-count-selected"); expect(writes()).toHaveLength(0);
    });
    it("preserves group zero, distance zero, source index zero and captured byte zero", async () => {
        show(); await screen.findByRole("link", { name: "Finding finding-1" }); const section = screen.getByRole("region", { name: "Response cluster items" }); expect(section).toHaveTextContent("Group: 0"); expect(section).toHaveTextContent("Cosine distance: 0.00000"); expect(section).toHaveTextContent("Exchange index: 0"); expect(section).toHaveTextContent("Captured bytes: 0"); expect(screen.getByRole("progressbar", { name: "Group 0 share" })).toHaveAttribute("value", String(2 / 3)); expect(within(section).getByRole("link")).toHaveAttribute("href", "/ui/findings/finding-1");
    });
    it("distinguishes insufficient data from completed and keeps exclusion reasons", async () => {
        runs = [insufficientClusterRun]; items = [{ finding_id: "finding-1", state: "insufficient_data", reason_code: "TOO_FEW_RESPONSES", captured_bytes: 0 }]; show(`?response_cluster=${insufficientClusterRun.run_id}`); await screen.findByRole("heading", { name: "Insufficient data" }); expect(within(detail()).queryByText("Completed")).not.toBeInTheDocument(); expect(await screen.findByText("TOO_FEW_RESPONSES")).toBeInTheDocument(); expect(screen.getByText(/at least three usable responses/)).toBeInTheDocument(); expect(screen.queryByRole("progressbar")).not.toBeInTheDocument(); expect(writes()).toHaveLength(0);
    });
    it.each(["missing", "unsupported", "truncated", "unavailable"] as const)("shows the %s item state and its reason without a group", async state => {
        items = [{ finding_id: "finding-1", state, reason_code: "SOURCE_LIMIT" }]; show(); const region = screen.getByRole("region", { name: "Campaign response clustering" }); await within(region).findByText("SOURCE_LIMIT"); const itemRegion = screen.getByRole("region", { name: "Response cluster items" }); expect(itemRegion).toHaveTextContent(state); expect(itemRegion).not.toHaveTextContent("Group:");
    });
    it("explains conservative exclusion of changed minimized artifacts", async () => {
        items = [{ finding_id: "finding-1", state: "unsupported", reason_code: "MINIMIZED_RESPONSE_UNAVAILABLE" }]; show(); expect(await screen.findByText(/Excluded because the artifact was changed during minimization/)).toBeInTheDocument(); expect(screen.getByText("MINIMIZED_RESPONSE_UNAVAILABLE")).toBeInTheDocument();
    });
    it("shows versioned provenance, limits, numerical group sizes and cohort limitations", async () => {
        show(); await screen.findByTestId("cluster-count-selected"); fireEvent.click(screen.getByText("Run provenance and limits")); expect(detail()).toHaveTextContent("tfidf-spherical-kmeans-v1"); expect(detail()).toHaveTextContent("finding_artifact_matched_responses"); expect(detail()).toHaveTextContent(responseClusterRun.input_sha256); expect(detail()).toHaveTextContent("3 / 2"); expect(detail()).toHaveTextContent("max body bytes: 16384"); expect(screen.getByRole("region", { name: "Cluster run limitations" })).toHaveTextContent("real_labeled_quality_unverified");
    });
    it("renders unfamiliar limitation codes as plain text", async () => {
        runs = [{ ...responseClusterRun, limitations: [...responseClusterRun.limitations, "__proto__", "<img src=x onerror=alert(1)>"] }]; show(); await screen.findByText("__proto__"); expect(screen.getByRole("region", { name: "Cluster run limitations" })).toHaveTextContent("<img src=x onerror=alert(1)>"); expect(document.querySelector("img")).toBeNull();
    });
    it("keeps the default panel inert and shows no disabled creation controls", () => {
        show(""); expect(screen.getByText(/Offline response clustering is paused/)).toBeInTheDocument(); expect(screen.queryByRole("button", { name: /New|Calculate|Train/ })).toBeNull(); expect(fetcher).not.toHaveBeenCalled();
    });
    it("keeps missing receipt diagnostics without listing unrelated history", async () => {
        show("?response_cluster=missing"); expect(await screen.findByRole("alert")).toHaveTextContent("cluster-404"); expect(writes()).toHaveLength(0);
        expect(fetcher.mock.calls.some(([url]) => String(url).includes("/campaigns/campaign-1/response-clusters"))).toBe(false);
    });
    it("paginates selected saved items without making history or computation requests", async () => {
        itemsPaged = true; show(); await screen.findByRole("link", { name: "Finding finding-50" }); const region = screen.getByRole("region", { name: "Response cluster items" });
        fireEvent.click(within(region).getByRole("button", { name: "Next" })); await within(region).findByRole("link", { name: "Finding finding-51" }); expect(writes()).toHaveLength(0);
        expect(fetcher.mock.calls.some(([url]) => String(url).includes("/campaigns/campaign-1/response-clusters"))).toBe(false);
    });
    it("rejects inconsistent receipt counters without showing a completed heading", async () => {
        runs = [{ ...responseClusterRun, excluded: 4 }]; show("?response_cluster=cluster-run-1"); await screen.findAllByRole("alert"); expect(within(detail()).queryByRole("heading", { name: "Completed" })).not.toBeInTheDocument(); expect(screen.queryByTestId("cluster-count-selected")).not.toBeInTheDocument();
    });
});

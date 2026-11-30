import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Link, Route, Routes, useLocation } from "react-router-dom";
import { fireEvent, render, screen } from "@/test/test-utils";
import CampaignDetailPage from "@/pages/CampaignDetailPage";
import { defaultCampaignConfig } from "@/components/CampaignConfigForm";
import { responseClusterItem, responseClusterRun } from "@/test/response-cluster-fixtures";
import { statsFixture } from "@/test/api-fixtures";

const fetcher = vi.fn(); const reply = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value });
function Finding() { const location = useLocation(); return <><h1>Finding detail</h1><Link to={(location.state as { from: string }).from}>Back to saved cluster run</Link></>; }
function show(query = "") { return render(<Routes><Route path="campaigns/:id" element={<CampaignDetailPage />} /><Route path="findings/:id" element={<Finding />} /></Routes>, { initialEntries: [`/ui/campaigns/campaign-1${query}`] }); }
beforeEach(() => {
    fetcher.mockReset().mockImplementation(async (raw: string) => {
        const url = new URL(raw, "https://local.test");
        if (url.pathname === "/api/v1/campaigns/campaign-1") return reply({ id: "campaign-1", name: "Offline cohort", status: "FINISHED", recording_ids: [], created_at: "2026-10-17T12:00:00Z", updated_at: "2026-10-17T12:00:00Z" });
        if (url.pathname.endsWith("/config")) return reply(defaultCampaignConfig);
        // Routing fixtures must satisfy the same statistics contract as a real server.
        if (url.pathname.endsWith("/stats")) return reply({ ...statsFixture, status: "FINISHED", server_errors: 5 });
        if (url.pathname.endsWith("/findings") || url.pathname.endsWith("/analysis-jobs")) return reply(undefined, 204);
        if (url.pathname.endsWith("/campaign-1/response-clusters")) return reply([responseClusterRun]);
        if (url.pathname === "/api/v1/response-clusters/cluster-run-1") return reply(responseClusterRun);
        if (url.pathname.endsWith("/cluster-run-1/items")) return reply([responseClusterItem]);
        return reply({ error: "NOT_FOUND", message: "Run not found", request_id: "cluster-run-404" }, 404);
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());

describe("Campaign cluster routing", () => {
    it("opens the clustering tab on a cold URL and returns to the saved run from a finding", async () => {
        show("?response_cluster=cluster-run-1"); await screen.findByTestId("cluster-count-selected"); expect(screen.getByRole("tab", { name: "Analysis" })).toHaveAttribute("aria-selected", "true"); fireEvent.click(await screen.findByRole("link", { name: "Finding finding-1" })); await screen.findByRole("heading", { name: "Finding detail" }); fireEvent.click(screen.getByRole("link", { name: "Back to saved cluster run" })); await screen.findByTestId("cluster-count-selected"); expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
    it("shows no clustering tab or ML requests without a historical URL", async () => {
        show(); await screen.findByRole("heading", { name: "Offline cohort" }); expect(screen.queryByRole("tab", { name: "Response clusters" })).toBeNull(); expect(fetcher.mock.calls.some(([url]) => String(url).includes("response-clusters"))).toBe(false);
    });
    it("keeps a missing selected run's error separate from existing history", async () => {
        show("?response_cluster=missing-run"); expect(await screen.findByRole("alert")).toHaveTextContent("cluster-run-404"); expect(screen.queryByRole("region", { name: "Saved response cluster runs" })).toBeNull(); expect(fetcher.mock.calls.some(([url]) => String(url).includes("campaign-1/response-clusters"))).toBe(false);
    });
});

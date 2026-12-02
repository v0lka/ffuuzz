import { campaignFixture } from "@/test/api-fixtures";
import { beforeEach, afterEach, describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent, within } from "@/test/test-utils";
import CampaignComparePage from "@/pages/CampaignComparePage";
import { endpointFixture, visualizationFixture } from "@/test/visualization-fixtures";
const fetcher = vi.fn();
let secondUnavailable = false;
let secondFails = false;
beforeEach(() => {
    secondUnavailable = false; secondFails = false;
    fetcher.mockReset().mockImplementation(async (url: string) => {
        let data: unknown;
        if (url.startsWith("/api/v1/campaigns?")) data = Array.from({ length: 5 }, (_, index) => ({ ...campaignFixture, id: `c${index + 1}`, name: `Campaign ${index + 1}`, status: "FINISHED" }));
        else if (url.endsWith("/visualization")) {
            const id = url.split("/")[4]!;
            if (id === "c2" && secondFails) return { ok: false, status: 503, json: async () => ({ error: "VISUALIZATION_FAILED", message: "snapshot failed", request_id: "snapshot-request" }) };
            data = { campaign_id: id, status: "FINISHED", visualization: visualizationFixture({ available: id !== "c2" || !secondUnavailable, endpoints_truncated: id === "c1", endpoints: id === "c2" ? [{ ...endpointFixture, requests_sent: 4, findings: 0 }, { ...endpointFixture, path: "/only-second", requests_sent: 0 }] : [endpointFixture] }) };
        } else throw new Error(`Unexpected request ${url}`);
        return { ok: true, status: 200, json: async () => data };
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());
const show = (query = "") => render(<CampaignComparePage />, { initialEntries: [`/ui/campaigns/compare${query}`] });
describe("Campaign comparison", () => {
    it("requires two selections, caps them at four, and compares identical normalized endpoints", async () => {
        show(); await screen.findByLabelText("Campaign 1 c1");
        expect(fetcher.mock.calls.some(([url]) => String(url).endsWith("/visualization"))).toBe(false);
        fireEvent.click(screen.getByLabelText("Campaign 1 c1")); fireEvent.click(screen.getByLabelText("Campaign 2 c2"));
        const table = await screen.findByRole("table", { name: "Campaign endpoint comparison" });
        expect(within(table).getByText("GET /items/{_}")).toBeInTheDocument();
        expect(within(table).queryByText("GET /only-second")).not.toBeInTheDocument();
        expect(table).toHaveTextContent("12"); expect(table).toHaveTextContent("4");
        fireEvent.click(screen.getByLabelText("Campaign 3 c3")); fireEvent.click(screen.getByLabelText("Campaign 4 c4"));
        expect(screen.getByLabelText("Campaign 5 c5")).toBeDisabled();
    });
    it("shows missing endpoints explicitly in the union instead of assigning zero", async () => {
        show("?id=c1&id=c2"); await screen.findByRole("table", { name: "Campaign endpoint comparison" });
        fireEvent.click(screen.getByLabelText("Shared endpoints only"));
        const row = screen.getByRole("row", { name: /GET \/only-second/ });
        expect(row).toHaveTextContent("Not present in retained coverage");
        expect(screen.getByText(/Endpoint coverage truncated/)).toBeInTheDocument();
    });
    it("preserves unavailable snapshots and errors while other columns remain useful", async () => {
        secondUnavailable = true; show("?id=c1&id=c2");
        await screen.findByText("Visualization unavailable for this run.");
        expect(screen.queryByRole("table", { name: "Campaign endpoint comparison" })).not.toBeInTheDocument();
        fireEvent.click(screen.getByLabelText("Shared endpoints only"));
        const table = await screen.findByRole("table", { name: "Campaign endpoint comparison" });
        expect(table).toHaveTextContent("Unavailable");
    });
    it("offers retry for server errors with request ID", async () => {
        secondFails = true; show("?id=c1&id=c2");
        expect(await screen.findByRole("alert")).toHaveTextContent("snapshot-request");
        secondFails = false; fireEvent.click(screen.getByRole("button", { name: "Retry snapshot" }));
        await screen.findByRole("table", { name: "Campaign endpoint comparison" });
    });
});

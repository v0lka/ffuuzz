import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useQueryClient, type QueryClient } from "@tanstack/react-query";
import { Route, Routes, useLocation, useNavigate } from "react-router-dom";
import { fireEvent, render, screen, waitFor } from "@/test/test-utils";
import CampaignDetailPage from "../CampaignDetailPage";
import { campaignFixture, statsFixture } from "@/test/api-fixtures";
import { defaultCampaignConfig } from "@/utils/campaignConfig";
import { visualizationFixture } from "@/test/visualization-fixtures";

const fetcher = vi.fn();
const reply = (body: unknown) => new Response(JSON.stringify(body));
const findingID = "30000000-0000-4000-8000-000000000001";
const writes = () => fetcher.mock.calls.filter(([, init]) => init?.method === "POST");
let client: QueryClient;
function Navigation() {
    client = useQueryClient();
    const location = useLocation(), navigate = useNavigate();
    return <><output aria-label="Workspace URL">{location.search}{location.hash}</output>
        <button onClick={() => navigate(-1)}>Browser back</button><button onClick={() => navigate(1)}>Browser forward</button></>;
}
function show(query = "") {
    return render(<><Navigation /><Routes><Route path="campaigns/:id" element={<CampaignDetailPage />} /></Routes></>, { initialEntries: [`/ui/campaigns/campaign-1${query}`] });
}
beforeEach(() => {
    fetcher.mockReset().mockImplementation(async (raw: string, init?: RequestInit) => {
        if (init?.method === "POST") throw new TypeError("Reply lost after submission");
        const path = new URL(raw, "https://local.test").pathname;
        if (path === "/api/v1/campaigns/campaign-1") return reply({ ...campaignFixture, status: "CREATED" });
        if (path.endsWith("/config")) return reply(defaultCampaignConfig);
        if (path.endsWith("/stats")) return reply({ ...statsFixture, status: "CREATED" });
        if (path.endsWith("/visualization")) return reply({ campaign_id: "campaign-1", status: "CREATED", visualization: visualizationFixture() });
        if (path.endsWith("/timeline")) return reply({ campaign_id: "campaign-1", limit: 50, offset: 0, items: [] });
        if (["/findings", "/analysis-jobs", "/llm-reports", "/runs"].some(suffix => path.endsWith(suffix))) return reply([]);
        throw new Error(`Unexpected read ${raw}`);
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());

describe("campaign workspace navigation", () => {
    it("preserves URL parameters, anchors and browser history without creating work", async () => {
        show("?tag=one&tag=two#saved-anchor");
        await screen.findByRole("heading", { name: "Campaign" });
        expect(fetcher.mock.calls.some(([url]) => /visualization|timeline|llm-reports|\/runs/.test(url))).toBe(false);
        fireEvent.click(screen.getByRole("tab", { name: "Execution" }));
        await screen.findByRole("region", { name: "Campaign visualization" });
        const url = screen.getByLabelText("Workspace URL").textContent!;
        expect(url).toContain("tag=one&tag=two"); expect(url).toContain("tab=execution#saved-anchor");
        fireEvent.click(screen.getByRole("button", { name: "Browser back" }));
        expect(screen.getByRole("tab", { name: /Findings/ })).toHaveAttribute("aria-selected", "true");
        expect(screen.getByLabelText("Workspace URL")).toHaveTextContent("?tag=one&tag=two#saved-anchor");
        fireEvent.click(screen.getByRole("button", { name: "Browser forward" }));
        expect(screen.getByRole("tab", { name: "Execution" })).toHaveAttribute("aria-selected", "true");
        expect(screen.getByRole("button", { name: "Start" })).toBeEnabled();
        expect(writes()).toHaveLength(0);
    });

    it("retains an uncertain batch submission and retries with its original key and body", async () => {
        show("?tab=analysis");
        fireEvent.click(await screen.findByRole("button", { name: "Batch LLM analyze" }));
        fireEvent.change(screen.getByLabelText("Finding IDs (optional)"), { target: { value: findingID } });
        await waitFor(() => expect(screen.getByRole("button", { name: "Create analysis job" })).toBeEnabled());
        fireEvent.click(screen.getByRole("button", { name: "Create analysis job" }));
        await screen.findByRole("button", { name: "Retry same submission" });
        const first = writes()[0]![1];
        fireEvent.click(screen.getByRole("tab", { name: /Findings/ }));
        expect(screen.queryByRole("button", { name: "Retry same submission" })).not.toBeInTheDocument();
        fireEvent.click(screen.getByRole("tab", { name: "Analysis" }));
        expect(screen.getByLabelText("Finding IDs (optional)")).toHaveValue(findingID);
        expect(screen.getByLabelText("Finding IDs (optional)")).toBeDisabled();
        expect(writes()).toHaveLength(1);
        fireEvent.click(screen.getByRole("button", { name: "Retry same submission" }));
        await waitFor(() => expect(writes()).toHaveLength(2));
        expect(writes()[1]![1].body).toBe(first.body);
        expect(new Headers(writes()[1]![1].headers).get("Idempotency-Key")).toBe(new Headers(first.headers).get("Idempotency-Key"));
    });

    it("retains report drafts and unknown-outcome protection while pausing hidden report reads", async () => {
        show("?tab=reports");
        fireEvent.click(await screen.findByRole("button", { name: "New LLM report" }));
        fireEvent.change(screen.getByLabelText("Report scope"), { target: { value: "selected" } });
        fireEvent.change(screen.getByLabelText("Finding IDs", { exact: true }), { target: { value: findingID } });
        fireEvent.click(screen.getByRole("button", { name: "Generate LLM report" }));
        await screen.findByRole("button", { name: "Start a new report request" });
        fireEvent.click(screen.getByRole("tab", { name: /Findings/ }));
        expect(client.getQueryCache().find({ queryKey: ["llmReports", "campaign", "campaign-1", 0] })?.isActive()).toBe(false);
        fireEvent.click(screen.getByRole("tab", { name: "Reports" }));
        expect(screen.getByLabelText("Finding IDs", { exact: true })).toHaveValue(findingID);
        expect(screen.getByRole("button", { name: "Start a new report request" })).toBeDisabled();
        expect(screen.getByRole("checkbox", { name: /I checked saved reports/ })).toBeDisabled();
        expect(writes()).toHaveLength(1);
    });

    it("moves tab focus with arrow keys without triggering operations", async () => {
        show(); await screen.findByRole("heading", { name: "Campaign" });
        for (const tab of screen.getAllByRole("tab")) expect(document.getElementById(tab.getAttribute("aria-controls")!)).toHaveAttribute("role", "tabpanel");
        const findings = screen.getByRole("tab", { name: /Findings/ });
        findings.focus(); fireEvent.keyDown(findings, { key: "ArrowRight" });
        expect(screen.getByRole("tab", { name: "Runs" })).toHaveFocus();
        expect(findings).toHaveAttribute("aria-selected", "true");
        expect(writes()).toHaveLength(0);
    });
});

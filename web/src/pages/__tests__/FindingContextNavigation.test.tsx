import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { Route, Routes, useLocation } from "react-router-dom";
import { fireEvent, render, screen, waitFor, within } from "@/test/test-utils";
import FindingsPage from "../FindingsPage";
import FindingDetailPage from "../FindingDetailPage";
import CampaignDetailPage from "../CampaignDetailPage";
import { FindingsTimeline } from "@/components/FindingsTimeline";
import { campaignFixture, statsFixture } from "@/test/api-fixtures";
import { evidenceFixture, findingFixture } from "@/test/finding-fixtures";
import { defaultCampaignConfig } from "@/utils/campaignConfig";
import { clampFindingOffset } from "@/hooks/findingListState";

const fetcher = vi.fn();
let fullPage = false;
const reply = (value: unknown) => new Response(JSON.stringify(value));
function Location() {
    const location = useLocation();
    return <output aria-label="Current URL">{location.pathname}{location.search}{location.hash}</output>;
}
function show(url: string) {
    return render(<><Location /><Routes>
        <Route path="/" element={<FindingsTimeline campaignId="campaign-1" />} />
        <Route path="findings" element={<FindingsPage />} />
        <Route path="findings/:id" element={<FindingDetailPage />} />
        <Route path="campaigns/:id" element={<CampaignDetailPage />} />
    </Routes></>, { initialEntries: [`/ui${url}`] });
}
beforeEach(() => {
    fullPage = false;
    fetcher.mockReset().mockImplementation(async (raw: string, init: RequestInit) => {
        if (init.method !== "GET") throw new Error("Context navigation must not create work");
        const url = new URL(raw, "https://local.test");
        const path = url.pathname;
        if (path === "/api/v1/campaigns") return reply([campaignFixture]);
        if (path === "/api/v1/campaigns/campaign-1") return reply({ ...campaignFixture, status: "FINISHED" });
        if (path.endsWith("/config")) return reply(defaultCampaignConfig);
        if (path.endsWith("/stats")) return reply({ ...statsFixture, status: "FINISHED" });
        if (path.endsWith("/timeline")) {
            const offset = Number(url.searchParams.get("offset") ?? 0);
            const items = Array.from({ length: offset === 50 ? 1 : 50 }, (_, index) => ({
                id: `event-${offset}-${index}`, created_at: findingFixture.created_at, type: findingFixture.type,
                status: findingFixture.status, severity: "HIGH", method: "POST", endpoint: "/api/items", mutation_type: "json",
            }));
            return reply({ campaign_id: "campaign-1", items, offset, limit: 50 });
        }
        if (path === "/api/v1/findings" || path.endsWith("/findings"))
            return reply(fullPage ? Array.from({ length: 20 }, (_, index) => ({ ...findingFixture, id: `finding-${index}` })) : [findingFixture]);
        if (/^\/api\/v1\/findings\/[^/]+$/.test(path)) return reply({ ...findingFixture, id: path.split("/").pop() });
        if (path.endsWith("/evidence")) return reply({ ...evidenceFixture, finding_id: path.split("/").slice(-2)[0] });
        return reply([]);
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());

it.each([
    ["Human review", "review"],
    ["View Artifact", "artifact"],
])("retains the source list through Actions → %s → Back", async (action, anchor) => {
    const search = "?campaign_id=campaign-1&review_label=false_positive&offset=20&tag=a&tag=b";
    show(`/findings${search}`);
    fireEvent.click(await screen.findByRole("button", { name: "Actions for finding finding-1" }));
    const dialog = await screen.findByRole("dialog", { name: "Finding actions" });
    fireEvent.click(within(dialog).getByRole("link", { name: action }));
    const back = await screen.findByRole("link", { name: "Back" });
    expect(screen.getByLabelText("Current URL")).toHaveTextContent(`/findings/finding-1#${anchor}`);
    expect(back).toHaveAttribute("href", `/ui/findings${search}#finding-row-finding-1`);
    fireEvent.click(back);
    await screen.findByRole("table", { name: "Findings" });
    expect(screen.getByLabelText("Filter findings by human review")).toHaveValue("false_positive");
    expect(screen.getByRole("button", { name: "Page 2" })).toBeInTheDocument();
    await waitFor(() => expect(document.getElementById("finding-row-finding-1")).toHaveFocus());
});

it("retains a campaign source when opening Human review through row actions", async () => {
    const search = "?tab=findings&finding_offset=20&finding_review_priority=0&tag=keep";
    show(`/campaigns/campaign-1${search}`);
    fireEvent.click(await screen.findByRole("button", { name: "Actions for finding finding-1" }));
    const dialog = await screen.findByRole("dialog", { name: "Finding actions" });
    fireEvent.click(within(dialog).getByRole("link", { name: "Human review" }));
    const back = await screen.findByRole("link", { name: "Back" });
    expect(back).toHaveAttribute("href", `/ui/campaigns/campaign-1${search}#finding-row-finding-1`);
    fireEvent.click(back);
    await screen.findByRole("table", { name: "Findings" });
    expect(screen.getByLabelText("Filter findings by human priority")).toHaveValue("0");
    expect(screen.getByRole("button", { name: "Page 2" })).toBeInTheDocument();
});

it("persists the timeline page and returns to its exact campaign workspace and event", async () => {
    const search = "?tab=findings&findings_view=timeline&finding_offset=20&finding_review_priority=0&tag=a&tag=b";
    show(`/campaigns/campaign-1${search}`);
    await screen.findByRole("list", { name: "Finding events" });
    fireEvent.click(screen.getByRole("button", { name: "Next" }));
    const link = await screen.findByRole("link", { name: "SERVER_ERROR" });
    expect(screen.getByLabelText("Current URL")).toHaveTextContent(`/campaigns/campaign-1${search}&timeline_offset=50`);
    fireEvent.click(link);
    const back = await screen.findByRole("link", { name: "Back" });
    expect(back).toHaveAttribute("href", `/ui/campaigns/campaign-1${search}&timeline_offset=50#finding-event-event-50-0`);
    fireEvent.click(back);
    await screen.findByRole("list", { name: "Finding events" });
    expect(screen.getByRole("button", { name: "Page 2" })).toBeInTheDocument();
    await waitFor(() => expect(document.getElementById("finding-event-event-50-0")).toHaveFocus());
});

it("returns a dashboard timeline finding to that campaign's timeline and selected page", async () => {
    show("/?tag=dashboard");
    await screen.findByRole("list", { name: "Finding events" });
    fireEvent.click(screen.getByRole("button", { name: "Next" }));
    fireEvent.click(await screen.findByRole("link", { name: "SERVER_ERROR" }));
    const back = await screen.findByRole("link", { name: "Back" });
    expect(back).toHaveAttribute("href", "/ui/campaigns/campaign-1?tab=findings&findings_view=timeline&timeline_offset=50#finding-event-event-50-0");
    fireEvent.click(back);
    await screen.findByRole("list", { name: "Finding events" });
    expect(screen.getByRole("button", { name: "Page 2" })).toBeInTheDocument();
});

it.each([
    "/findings?offset=1000000",
    "/campaigns/campaign-1?tab=findings&finding_offset=1000000",
    "/campaigns/campaign-1?tab=findings&findings_view=timeline&timeline_offset=1000000",
])("disables Next at the supported findings boundary: %s", async (url) => {
    fullPage = true; show(url);
    await screen.findByRole(url.includes("timeline") ? "list" : "table", { name: url.includes("timeline") ? "Finding events" : "Findings" });
    expect(screen.getByRole("button", { name: "Next" })).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "Next" }));
    expect(screen.getByLabelText("Current URL")).toHaveTextContent(url);
    expect(clampFindingOffset(1_000_020)).toBe(1_000_000);
    expect(clampFindingOffset(-20)).toBe(0);
});

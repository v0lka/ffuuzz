import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Route, Routes, useLocation } from "react-router-dom";
import { fireEvent, render, screen, waitFor } from "@/test/test-utils";
import FindingsPage from "../FindingsPage";
import FindingDetailPage from "../FindingDetailPage";
import CampaignDetailPage from "../CampaignDetailPage";
import { campaignFixture, statsFixture } from "@/test/api-fixtures";
import { findingFixture, evidenceFixture } from "@/test/finding-fixtures";
import { defaultCampaignConfig } from "@/utils/campaignConfig";
import { changeFindingListSearch, readFindingListState } from "@/hooks/findingListState";

const fetcher = vi.fn();
const finding = { ...findingFixture, severity: "HIGH", human_review: { revision: 3, label: "false_positive", priority: 0 } };
const reply = (value: unknown) => new Response(JSON.stringify(value));
function Navigation() {
    const location = useLocation();
    return <output aria-label="Current list URL">{location.pathname}{location.search}{location.hash}</output>;
}
function show(url: string) {
    return render(<><Navigation /><Routes>
        <Route path="findings" element={<FindingsPage />} />
        <Route path="findings/:id" element={<FindingDetailPage />} />
        <Route path="campaigns/:id" element={<CampaignDetailPage />} />
    </Routes></>, { initialEntries: [`/ui${url}`] });
}
beforeEach(() => {
    fetcher.mockReset().mockImplementation(async (raw: string, init: RequestInit) => {
        if (init.method !== "GET") throw new Error("Navigation must not create work");
        const path = new URL(raw, "https://local.test").pathname;
        if (path === "/api/v1/campaigns") return reply([campaignFixture]);
        if (path === "/api/v1/campaigns/campaign-1") return reply({ ...campaignFixture, status: "FINISHED" });
        if (path.endsWith("/config")) return reply(defaultCampaignConfig);
        if (path.endsWith("/stats")) return reply({ ...statsFixture, status: "FINISHED" });
        if (path === "/api/v1/findings" || path.endsWith("/findings")) return reply([finding]);
        if (path === "/api/v1/findings/finding-1") return reply(finding);
        if (path.endsWith("/evidence")) return reply(evidenceFixture);
        return reply([]);
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());

describe("finding investigation context", () => {
    it("restores all global filters, the page and row focus after returning from a finding", async () => {
        const search = "?campaign_id=campaign-1&type=SERVER_ERROR&status=CONFIRMED&severity=HIGH&review_label=false_positive&review_priority=0&offset=20&tag=one&tag=two";
        show(`/findings${search}`);
        fireEvent.click(await screen.findByRole("link", { name: "POST /api/items" }));
        const back = await screen.findByRole("link", { name: "Back" });
        expect(back).toHaveAttribute("href", `/ui/findings${search}#finding-row-finding-1`);
        fireEvent.click(back);
        await screen.findByRole("table", { name: "Findings" });
        expect(screen.getByLabelText("Filter findings by campaign")).toHaveValue("campaign-1");
        expect(screen.getByLabelText("Filter findings by status")).toHaveValue("CONFIRMED");
        expect(screen.getByLabelText("Filter findings by severity")).toHaveValue("HIGH");
        expect(screen.getByLabelText("Filter findings by human review")).toHaveValue("false_positive");
        expect(screen.getByLabelText("Filter findings by human priority")).toHaveValue("0");
        expect(screen.getByRole("button", { name: "Page 2" })).toBeInTheDocument();
        await waitFor(() => expect(document.getElementById("finding-row-finding-1")).toHaveFocus());
        const read = fetcher.mock.calls.find(([url]) => url.startsWith("/api/v1/findings?"));
        expect(read?.[0]).toContain("review_priority=0");
    });

    it("resets the page on a filter change while retaining unrelated repeated URL parameters", async () => {
        show("/findings?offset=40&tag=one&tag=two");
        await screen.findByRole("table", { name: "Findings" });
        fireEvent.change(screen.getByLabelText("Filter findings by human review"), { target: { value: "unreviewed" } });
        await waitFor(() => expect(screen.getByLabelText("Current list URL")).toHaveTextContent("/findings?tag=one&tag=two&review_label=unreviewed"));
        expect(await screen.findByRole("button", { name: "Page 1" })).toBeInTheDocument();
        expect(fetcher.mock.calls.some(([url]) => url.includes("review_label=unreviewed") && url.includes("offset=0"))).toBe(true);
    });

    it("restores campaign finding filters and pagination without losing its workspace view", async () => {
        const search = "?tab=findings&findings_view=table&finding_offset=20&finding_review_label=false_positive&finding_review_priority=0&tag=keep";
        show(`/campaigns/campaign-1${search}`);
        fireEvent.click(await screen.findByRole("link", { name: "POST /api/items" }));
        const back = await screen.findByRole("link", { name: "Back" });
        expect(back).toHaveAttribute("href", `/ui/campaigns/campaign-1${search}#finding-row-finding-1`);
        fireEvent.click(back);
        await screen.findByRole("table", { name: "Findings" });
        expect(screen.getByLabelText("Filter findings by human review")).toHaveValue("false_positive");
        expect(screen.getByRole("button", { name: "Page 2" })).toBeInTheDocument();
        expect(fetcher.mock.calls.some(([url]) => url.includes("/campaigns/campaign-1/findings?") && url.includes("offset=20") && url.includes("review_priority=0"))).toBe(true);
    });
});

describe("saved finding-list URLs", () => {
    it("rejects malformed or unbounded offsets and unsupported filter values", () => {
        for (const offset of ["-20", "NaN", "1.5", "1000001", "999999999999999999999999999999999999"])
            expect(readFindingListState(`?offset=${offset}`).offset).toBe(0);
        expect(readFindingListState("?severity=madeup&review_priority=-1&review_label=bad").filters).toMatchObject({ severity: "", review_priority: "", review_label: "" });
        expect(readFindingListState("?finding_offset=20&finding_review_priority=0", "finding_")).toMatchObject({ offset: 20, filters: { review_priority: "0" } });
    });
    it("updates only its list context and preserves saved resource links", () => {
        expect(changeFindingListSearch("?tag=a&tag=b&tab=analysis&analysis_job=job-1&finding_offset=20", "finding_", { review_label: "unknown" }))
            .toBe("?tag=a&tag=b&tab=analysis&analysis_job=job-1&finding_review_label=unknown");
    });
});

import { describe, expect, it } from "vitest";
import { render, screen, within } from "@/test/test-utils";
import { CampaignTable } from "../CampaignTable";
import { campaignFixture } from "@/test/api-fixtures";

// Shared columns keep their semantics when either page selects its time field.
describe("campaign table", () => {
    it.each(["created_at", "started_at"] as const)("renders counters, links and the chosen %s timestamp", timeField => {
        const campaign = { ...campaignFixture, created_at: "2026-10-20T10:00:00Z", started_at: "2026-10-21T11:00:00Z", progress: { tests_done: 42, findings_total: 7, started_at: "2026-10-21T11:00:00Z" } };
        render(<CampaignTable campaigns={[campaign]} timeField={timeField} />, { initialEntries: ["/ui"] });
        const table = screen.getByRole("table", { name: "Campaigns" });
        expect(within(table).getByRole("columnheader", { name: timeField === "created_at" ? "Created" : "Started" })).toBeInTheDocument();
        expect(within(table).getByRole("link", { name: campaign.name })).toHaveAttribute("href", `/ui/campaigns/${campaign.id}`);
        expect(table).toHaveTextContent(campaign.status); expect(table).toHaveTextContent("42"); expect(table).toHaveTextContent("7");
        expect(table.querySelector(`[title="${campaign[timeField]}"]`)).toBeInTheDocument();
    });
    it("keeps unavailable start time and absent counters explicit", () => {
        render(<CampaignTable campaigns={[{ ...campaignFixture, started_at: undefined }]} timeField="started_at" />, { initialEntries: ["/ui"] });
        const row = screen.getAllByRole("row")[1]!;
        expect(within(row).getAllByRole("cell").map(cell => cell.textContent)).toEqual([campaignFixture.name, campaignFixture.status, "0", "0", "-"]);
    });
});

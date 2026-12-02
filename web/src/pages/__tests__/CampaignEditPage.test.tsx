import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Link, Route, Routes } from "react-router-dom";
import { fireEvent, render, screen } from "@/test/test-utils";
import { campaignFixture, recordingFixture } from "@/test/api-fixtures";
import { defaultCampaignConfig } from "@/utils/campaignConfig";
import CampaignEditPage from "../CampaignEditPage";

let firstName = "Campaign A";
vi.mock("@/hooks/queries", () => ({
    useCampaign: (id: string) => ({ data: { ...campaignFixture, id, name: id === "a" ? firstName : "Campaign B", status: "CREATED", recording_ids: [recordingFixture.id] } }),
    useCampaignConfig: () => ({ data: defaultCampaignConfig }),
    useRecordingChoices: () => ({ data: { pages: [[recordingFixture]] } }),
    useUpdateCampaign: () => ({ mutate: vi.fn(), isPending: false }),
    useMutationCatalog: () => ({ data: { categories: [] } }),
}));

function editor() { return <><Link to="/campaigns/b/edit">Edit B</Link><Routes><Route path="/campaigns/:id/edit" element={<CampaignEditPage />} /></Routes></>; }
beforeEach(() => {
    firstName = "Campaign A";
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ backends: [] }))));
});
afterEach(() => vi.unstubAllGlobals());

describe("Campaign editor identity", () => {
    it("initializes another cached campaign without carrying the previous campaign draft", () => {
        render(editor(), { initialEntries: ["/ui/campaigns/a/edit"] });
        const name = screen.getByLabelText("Campaign name");
        fireEvent.change(name, { target: { value: "Unsaved A" } });
        fireEvent.change(screen.getByLabelText("Target base URL"), { target: { value: "https://draft.example" } });
        fireEvent.click(screen.getByRole("link", { name: "Edit B" }));
        expect(screen.getByLabelText("Campaign name")).toHaveValue("Campaign B");
        expect(screen.getByLabelText("Target base URL")).not.toHaveValue("https://draft.example");
    });

    it("preserves an unsaved draft when the same campaign is refreshed", () => {
        const view = render(editor(), { initialEntries: ["/ui/campaigns/a/edit"] });
        fireEvent.change(screen.getByLabelText("Campaign name"), { target: { value: "Unsaved A" } });
        firstName = "Refreshed A"; view.rerender(editor());
        expect(screen.getByLabelText("Campaign name")).toHaveValue("Unsaved A");
        expect(screen.getByText("Refreshed A")).toBeInTheDocument();
    });
});

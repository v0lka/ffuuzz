import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@/test/test-utils";
import { CampaignInputRetention, inputRetentionError } from "../CampaignInputRetention";
import { CampaignConfigForm } from "../CampaignConfigForm";
import { defaultCampaignConfig } from "@/utils/campaignConfig";
import { recordingFixture } from "@/test/api-fixtures";
import type { CampaignConfig } from "@/types/api";

function Draft({ initial }: { initial?: CampaignConfig["reproducibility"] }) {
    const [value, setValue] = useState(initial);
    return <><CampaignInputRetention value={value} onChange={setValue} /><output aria-label="Retention draft">{JSON.stringify(value ?? null)}</output></>;
}
describe("explicit saved input retention", () => {
    it("defaults to off, explains credentials and deletion, and enables a 24 hour expiry only after a click", () => {
        render(<Draft />, { initialEntries: ["/ui"] });
        const toggle = screen.getByRole("checkbox", { name: "Keep inputs to repeat this run later" }); expect(toggle).not.toBeChecked();
        expect(screen.queryByRole("spinbutton")).not.toBeInTheDocument();
        expect(screen.getByText(/Saved inputs can contain cookies/)).toHaveTextContent("delete a snapshot from run history");
        fireEvent.click(toggle); expect(screen.getByRole("spinbutton")).toHaveValue(24);
        expect(JSON.parse(screen.getByLabelText("Retention draft").textContent!)).toEqual({ retain_inputs: true, retention_hours: 24 });
        fireEvent.change(screen.getByRole("spinbutton"), { target: { value: "168" } });
        fireEvent.click(toggle);
        expect(JSON.parse(screen.getByLabelText("Retention draft").textContent!)).toEqual({ retain_inputs: false });
        expect(screen.getByText(/Turning this off affects future runs/)).toBeInTheDocument();
    });
    it.each([undefined, 0])("shows the default for an enabled saved setting with hours %s", retention_hours => {
        render(<Draft initial={{ retain_inputs: true, retention_hours }} />, { initialEntries: ["/ui"] }); expect(screen.getByRole("spinbutton")).toHaveValue(24);
    });
    it("rejects fractional and out of range retention while preserving backend defaults", () => {
        for (const retention_hours of [-1, 169, 1.5]) expect(inputRetentionError({ retain_inputs: true, retention_hours })).toBeTruthy();
        for (const retention_hours of [undefined, 0, 1, 168]) expect(inputRetentionError({ retain_inputs: true, retention_hours })).toBeNull();
    });
    it("submits an explicit retention choice through the existing edit workflow", async () => {
        const submit = vi.fn(); const original = globalThis.fetch;
        globalThis.fetch = vi.fn(async (url, init) => new Response(JSON.stringify(String(url).endsWith("/validate") ? JSON.parse(String(init?.body)) : { backends: [] })));
        try {
            render(<CampaignConfigForm initialName="Retention campaign" initialRecordingIDs={[recordingFixture.id]} initialConfig={{ ...defaultCampaignConfig, target: { base_url: "https://example.test" } }} recordings={[recordingFixture]} submitLabel="Save Changes" isPending={false} onSubmit={submit} />, { initialEntries: ["/ui"] });
            fireEvent.click(screen.getByRole("checkbox", { name: "Keep inputs to repeat this run later" }));
            fireEvent.change(screen.getByRole("spinbutton", { name: "Keep inputs for (hours)" }), { target: { value: "48" } });
            fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
            await waitFor(() => expect(submit).toHaveBeenCalledOnce());
            expect(submit.mock.calls[0]![0].config.reproducibility).toEqual({ retain_inputs: true, retention_hours: 48 });
        } finally { globalThis.fetch = original; }
    });
});

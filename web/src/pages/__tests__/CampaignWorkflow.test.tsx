import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, waitFor, fireEvent } from "@/test/test-utils";
import userEvent from "@testing-library/user-event";
import CampaignCreatePage from "@/pages/CampaignCreatePage";
import { CampaignConfigForm, defaultCampaignConfig } from "@/components/CampaignConfigForm";
import type { CreateCampaignRequest, CampaignConfig, RecordingSession } from "@/types/api";
import { campaignFixture } from "@/test/api-fixtures";
import { creationFixture, createdCampaignId } from "@/test/campaign-creation-fixtures";
import { campaignCommandResponse } from "@/test/campaign-command-fixtures";
import { browserRecordingID } from "@/test/browser-capture-fixtures";

const seed = (n: number): RecordingSession => ({ id: `seed-${String(n).padStart(3, "0")}`, created_at: "2026-10-16T00:00:00Z", schema_version: 1, kind: "independent", source: "proxy", target: { scheme: "https", host: "example.test", port: 443, path: "/api" } });
let saved: CreateCampaignRequest | undefined;
let rejectValidation: boolean;
beforeEach(() => {
    saved = undefined; rejectValidation = false;
    vi.stubGlobal("fetch", vi.fn().mockImplementation(async (url: string, init: RequestInit = {}) => {
        let data: unknown = {};
        if (url === "/api/v1/llm/backends") data = { backends: [] };
        else if (url.includes("/recordings?")) data = url.includes("offset=50") ? [seed(51)] : Array.from({ length: 50 }, (_, index) => seed(index + 1));
        else if (url.startsWith(`/api/v1/recordings/${browserRecordingID}?`)) data = { ...seed(52), id: browserRecordingID };
        else if (url.includes("/catalog/")) data = { categories: [] };
        else if (url.endsWith("/validate")) {
            if (rejectValidation) return { ok: false, status: 422, json: async () => ({ error: "INVALID_CONFIG", message: "invalid grammar: expected a production", request_id: "validation-id" }) };
            data = JSON.parse(String(init.body));
        } else if (url.endsWith("/campaigns") && init.method === "POST") { saved = JSON.parse(String(init.body)) as CreateCampaignRequest; return campaignCommandResponse(creationFixture); }
        else if (url === `/api/v1/campaigns/${createdCampaignId}`) data = { ...campaignFixture, id: createdCampaignId, status: "CREATED" };
        else throw new Error(`Unexpected request: ${url}`);
        return { ok: true, status: 200, json: async () => data };
    }));
});
describe("Campaign workflow", () => {
    it("preselects the linked recording outside the current page without creating a campaign", async () => {
        render(<CampaignCreatePage />, { initialEntries: [`/ui/campaigns/new?recording_id=${browserRecordingID}`] });
        expect(await screen.findByRole("checkbox", { name: new RegExp(browserRecordingID) })).toBeChecked();
        expect(screen.getByRole("checkbox", { name: /seed-001/ })).not.toBeChecked();
        expect(saved).toBeUndefined();
    });
    it("keeps retention off until explicitly enabled and includes its TTL in the validated wizard review", async () => {
        render(<CampaignCreatePage />, { initialEntries: ["/ui"] });
        await userEvent.click(await screen.findByRole("checkbox", { name: /seed-001/ }));
        await userEvent.type(screen.getByRole("textbox", { name: "Campaign name" }), "Repeatable campaign");
        await userEvent.click(screen.getByRole("button", { name: "Next" }));
        const retention = screen.getByRole("checkbox", { name: "Keep inputs to repeat this run later" }); expect(retention).not.toBeChecked();
        await userEvent.click(retention); fireEvent.change(screen.getByRole("spinbutton", { name: "Keep inputs for (hours)" }), { target: { value: "72" } });
        for (let step = 0; step < 3; step++) await userEvent.click(screen.getByRole("button", { name: "Next" }));
        await userEvent.click(screen.getByRole("button", { name: "Review configuration" }));
        expect(await screen.findByText("Saved run inputs: kept for 72 hours")).toBeInTheDocument();
        await userEvent.click(screen.getByRole("button", { name: "Create Campaign" }));
        await waitFor(() => expect(saved?.config.reproducibility).toEqual({ retain_inputs: true, retention_hours: 72 }));
    });
    it("creates a formal campaign without ML settings, checks or disabled cards", async () => {
        render(<CampaignCreatePage />, { initialEntries: ["/ui"] });
        await userEvent.click(await screen.findByRole("checkbox", { name: /seed-001/ }));
        await userEvent.type(screen.getByRole("textbox", { name: "Campaign name" }), "Formal campaign");
        for (let step = 0; step < 3; step++) await userEvent.click(screen.getByRole("button", { name: "Next" }));
        expect(screen.queryByRole("checkbox", { name: /Isolation Forest|embeddings/ })).toBeNull();
        await userEvent.click(screen.getByRole("button", { name: "Next" })); await userEvent.click(screen.getByRole("button", { name: "Review configuration" }));
        await screen.findByRole("region", { name: "Validated campaign review" }); await userEvent.click(screen.getByRole("button", { name: "Create Campaign" }));
        await waitFor(() => expect(saved).toBeDefined()); expect(saved?.config.ml).toBeUndefined();
        expect((fetch as ReturnType<typeof vi.fn>).mock.calls.some(([url]) => String(url).includes("/ml/"))).toBe(false);
    });
    it("blocks saved enabled ML until explicitly disabled and preserves unrelated settings", async () => {
        const onSubmit = vi.fn(); const ml = { isolation_forest: { enabled: true, seed: 0, training_samples: 64 }, embeddings: { enabled: true, threshold: .4 } };
        const initialConfig = { ...defaultCampaignConfig, ml, baseline: { max_age_seconds: 120 } };
        const view = render(<CampaignConfigForm initialName="Saved campaign" initialRecordingIDs={[seed(1).id]} initialConfig={initialConfig} recordings={[seed(1)]} submitLabel="Save Changes" isPending={false} onSubmit={onSubmit} />, { initialEntries: ["/ui"] });
        fireEvent.submit(view.container.querySelector("form")!); expect(onSubmit).not.toHaveBeenCalled();
        expect((fetch as ReturnType<typeof vi.fn>).mock.calls.some(([url]) => String(url).endsWith("/validate"))).toBe(false);
        fireEvent.click(screen.getByRole("button", { name: "Disable ML for this campaign" })); fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
        await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
        expect(onSubmit.mock.calls[0]![0].config).toMatchObject({ baseline: { max_age_seconds: 120 }, ml: { isolation_forest: { ...ml.isolation_forest, enabled: false }, embeddings: { ...ml.embeddings, enabled: false } } });
    });
    it("keeps selections when loading recordings after the first 50 and submits a validated configuration", async () => {
        render(<CampaignCreatePage />, { initialEntries: ["/ui"] });
        await userEvent.click(await screen.findByRole("checkbox", { name: /seed-001/ }));
        await userEvent.click(screen.getByRole("button", { name: "Load more recordings" }));
        await userEvent.click(await screen.findByRole("checkbox", { name: /seed-051/ }));
        expect(screen.getByRole("checkbox", { name: /seed-001/ })).toBeChecked();
        await userEvent.type(screen.getByRole("textbox", { name: "Campaign name" }), "Paged recordings");
        await userEvent.click(screen.getByRole("button", { name: "Next" }));
        expect(screen.getByRole("textbox", { name: "Target base URL" })).toHaveValue("https://example.test:443");
        for (let step = 0; step < 3; step++) await userEvent.click(screen.getByRole("button", { name: "Next" }));
        await userEvent.click(screen.getByRole("button", { name: "Review configuration" }));
        await screen.findByRole("region", { name: "Validated campaign review" });
        await userEvent.click(screen.getByRole("button", { name: "Create Campaign" }));
        await waitFor(() => expect(saved?.recording_ids).toEqual(["seed-001", "seed-051"]));
        expect(saved?.config.limits.max_tests).toBeGreaterThan(0);
        expect(saved?.config.mutations.primitive_body).toBe(false);
    });
    it("shows server validation errors and preserves unedited config fields when editing", async () => {
        const onSubmit = vi.fn();
        const config = { ...defaultCampaignConfig, target: { base_url: "https://example.test" }, baseline: { max_age_seconds: 120 }, extraction_rules: [{ name: "id", source: "body", regex: "(id)" }], mutations: { ...defaultCampaignConfig.mutations, xml_body: true, xml_operators: ["xxe"], max_body_len: 2048 } };
        render(<CampaignConfigForm initialName="Existing campaign" initialRecordingIDs={[seed(51).id]} initialConfig={config} recordings={[seed(51)]} submitLabel="Save Changes" isPending={false} onSubmit={onSubmit} />, { initialEntries: ["/ui"] });
        rejectValidation = true;
        await userEvent.click(screen.getByRole("button", { name: "Save Changes" }));
        expect(await screen.findByRole("alert")).toHaveTextContent("invalid grammar");
        expect(onSubmit).not.toHaveBeenCalled();
        rejectValidation = false;
        await userEvent.click(screen.getByRole("button", { name: "Save Changes" }));
        await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
        const submitted = (onSubmit.mock.calls[0]![0] as { config: CampaignConfig }).config;
        expect(submitted).toEqual(config);
    });
});

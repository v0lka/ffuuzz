import { afterEach, expect, it, vi } from "vitest";
import { useQueryClient, type QueryClient } from "@tanstack/react-query";
import { Route, Routes } from "react-router-dom";
import { act, fireEvent, render, screen, waitFor } from "@/test/test-utils";
import { campaignFixture, recordingFixture } from "@/test/api-fixtures";
import { defaultCampaignConfig } from "@/utils/campaignConfig";
import type { CampaignConfigSnapshot } from "@/types/api";
import { queryKeys } from "@/hooks/queries";
import CampaignEditPage from "../CampaignEditPage";

afterEach(() => vi.unstubAllGlobals());

it("keeps a conflicting config draft when newer data arrives during validation", async () => {
    const campaign = { ...campaignFixture, name: "Saved campaign", status: "CREATED", recording_ids: [recordingFixture.id] };
    const original = { ...defaultCampaignConfig, target: { base_url: "https://saved.test" } };
    let current = { ...original, config_revision: "a".repeat(64) };
    let client!: QueryClient;
    let finishValidation!: (value: Response) => void;
    const validation = new Promise<Response>(resolve => { finishValidation = resolve; });
    const update = vi.fn();
    const fetcher = vi.fn(async (url: string, init?: RequestInit) => {
        const path = new URL(url, "http://localhost").pathname;
        if (path === `/api/v1/campaigns/${campaign.id}/config`) return Response.json(current);
        if (path === `/api/v1/campaigns/${campaign.id}`) {
            if (init?.method === "POST") update(init.body);
            return Response.json(campaign);
        }
        if (path === "/api/v1/campaigns/validate") return validation;
        if (path === "/api/v1/recordings") return Response.json([recordingFixture]);
        return Response.json([]);
    });
    vi.stubGlobal("fetch", fetcher);
    function Editor() {
        client = useQueryClient();
        return <CampaignEditPage />;
    }
    render(<Routes><Route path="/campaigns/:id/edit" element={<Editor />} /></Routes>, { initialEntries: [`/ui/campaigns/${campaign.id}/edit`] });

    const target = await screen.findByLabelText("Target base URL");
    fireEvent.change(target, { target: { value: "https://draft.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(fetcher.mock.calls.some(([url]) => url.endsWith("/validate"))).toBe(true));
    current = { ...original, config_revision: "b".repeat(64), limits: { ...original.limits, max_tests: 500 } };
    await act(async () => { await client.refetchQueries({ queryKey: queryKeys.campaigns.config(campaign.id) }); });
    await act(async () => finishValidation(Response.json({ ...original, target: { base_url: "https://draft.test" } })));

    expect(await screen.findByText(/This campaign changed on the server/)).toBeVisible();
    expect(target).toHaveValue("https://draft.test");
    expect(update).not.toHaveBeenCalled();
});

function editFixture({ delayed = false, revision, recordingRevision, patterns = [" trailing space "], stale }: { delayed?: boolean; revision?: string; recordingRevision?: string; patterns?: string[]; stale?: "config" | "recordings" } = {}) {
    const campaign = { ...campaignFixture, name: "Saved campaign", status: "CREATED", recording_ids: [recordingFixture.id], recording_revision: recordingRevision };
    const original: CampaignConfigSnapshot = { ...defaultCampaignConfig, target: { base_url: "https://saved.test" }, anomaly: { ...defaultCampaignConfig.anomaly, regex_patterns: patterns }, config_revision: revision };
    let current = original;
    let client!: QueryClient;
    let complete!: (value: Response) => void;
    const validation = new Promise<Response>(resolve => { complete = resolve; });
    const writes = vi.fn();
    const validate = vi.fn();
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
        const path = new URL(url, "http://localhost").pathname;
        if (path === `/api/v1/campaigns/${campaign.id}/config`) return Response.json(current);
        if (path === `/api/v1/campaigns/${campaign.id}`) {
            if (init?.method === "POST") {
                writes(JSON.parse(String(init.body)));
                if (stale) return Response.json({ error: stale === "config" ? "CAMPAIGN_CONFIG_CHANGED" : "CAMPAIGN_RECORDINGS_CHANGED", message: "campaign changed", request_id: "test" }, { status: 409 });
            }
            return Response.json(campaign);
        }
        if (path === "/api/v1/campaigns/validate") {
            validate(init?.signal);
            return delayed ? validation : Response.json(original);
        }
        if (path === "/api/v1/recordings") return Response.json([recordingFixture]);
        return Response.json([]);
    }));
    function Editor() {
        client = useQueryClient();
        return <CampaignEditPage />;
    }
    const view = render(<Routes><Route path="/campaigns/:id/edit" element={<Editor />} /><Route path="/campaigns/:id" element={<p>Campaign details</p>} /></Routes>, { initialEntries: [`/ui/campaigns/${campaign.id}/edit`] });
    return { ...view, original, writes, validate, complete, refreshConfig: (next: typeof original) => {
        current = next;
        return client.refetchQueries({ queryKey: queryKeys.campaigns.config(campaign.id) });
    } };
}

it("keeps saved regex bytes and submits the original revision with a settings edit", async () => {
    const revision = "a".repeat(64);
    const { writes, original } = editFixture({ revision });
    fireEvent.change(await screen.findByLabelText("Target base URL"), { target: { value: "https://draft.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(writes).toHaveBeenCalledTimes(1));
    const request = writes.mock.calls[0]![0];
    expect(request.expected_config_revision).toBe(revision);
    expect(request.config.anomaly.regex_patterns).toEqual(original.anomaly.regex_patterns);
    expect(request.config).not.toHaveProperty("config_revision");
});

it("keeps the draft when the server detects a race after the local check", async () => {
    const revision = "a".repeat(64);
    const { writes } = editFixture({ revision, stale: "config" });
    const target = await screen.findByLabelText("Target base URL");
    fireEvent.change(target, { target: { value: "https://draft.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    expect(await screen.findByText(/This campaign changed on the server/)).toBeVisible();
    expect(target).toHaveValue("https://draft.test");
    expect(writes).toHaveBeenCalledWith(expect.objectContaining({ expected_config_revision: revision }));
});

it("clears the last recording as an explicit empty selection", async () => {
    const { writes, validate } = editFixture();
    await screen.findByLabelText("Target base URL");
    fireEvent.click(screen.getByRole("checkbox", { name: new RegExp(recordingFixture.id) }));
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(writes).toHaveBeenCalledWith({ recording_ids: [] }));
    expect(validate).not.toHaveBeenCalled();
});

it("submits the original recording revision and keeps the draft if the selection changed", async () => {
    const recordingRevision = "b".repeat(64);
    const { writes, validate } = editFixture({ recordingRevision, stale: "recordings" });
    await screen.findByLabelText("Target base URL");
    const choice = screen.getByRole("checkbox", { name: new RegExp(recordingFixture.id) });
    fireEvent.click(choice);
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    expect(await screen.findByText(/This campaign changed on the server/)).toBeVisible();
    expect(writes).toHaveBeenCalledWith({ recording_ids: [], expected_recording_revision: recordingRevision });
    expect(choice).not.toBeChecked();
    expect(validate).not.toHaveBeenCalled();
});

it("does not treat an omitted empty regex list as a concurrent edit", async () => {
    const { original, writes, validate, complete, refreshConfig } = editFixture({ delayed: true, patterns: [], revision: "a".repeat(64) });
    fireEvent.change(await screen.findByLabelText("Target base URL"), { target: { value: "https://draft.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(validate).toHaveBeenCalled());
    // An omitted empty list and an explicit empty list have the same revision.
    const anomaly = { ...original.anomaly };
    delete anomaly.regex_patterns;
    await act(async () => { await refreshConfig({ ...original, anomaly }); });
    await act(async () => complete(Response.json(original)));
    await waitFor(() => expect(writes).toHaveBeenCalledTimes(1));
});

it("keeps an edited draft without writing settings when the revision is missing", async () => {
    const { writes } = editFixture();
    const target = await screen.findByLabelText("Target base URL");
    fireEvent.change(target, { target: { value: "https://draft.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    expect(await screen.findByText(/did not provide a configuration revision/)).toBeVisible();
    expect(target).toHaveValue("https://draft.test");
    expect(writes).not.toHaveBeenCalled();
});

it("aborts validation when leaving the editor before its response", async () => {
    const { original, writes, validate, complete } = editFixture({ delayed: true });
    fireEvent.change(await screen.findByLabelText("Target base URL"), { target: { value: "https://draft.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(validate).toHaveBeenCalledTimes(1));
    const signal = validate.mock.calls[0]![0];
    fireEvent.click(screen.getByRole("link", { name: "Back to campaign" }));
    expect(await screen.findByText("Campaign details")).toBeVisible();
    expect(signal.aborted).toBe(true);
    await act(async () => complete(Response.json(original)));
    expect(writes).not.toHaveBeenCalled();
});

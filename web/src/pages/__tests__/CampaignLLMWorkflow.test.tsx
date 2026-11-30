import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { Route, Routes, useParams } from "react-router-dom";
import { fireEvent, render, screen, waitFor } from "@/test/test-utils";
import CampaignCreatePage from "@/pages/CampaignCreatePage";
import { campaignFixture } from "@/test/api-fixtures";
import { campaignCommandFixture, campaignCommandResponse } from "@/test/campaign-command-fixtures";
import { creationFixture } from "@/test/campaign-creation-fixtures";
import { CampaignConfigForm } from "@/components/CampaignConfigForm";
import type { CampaignConfig, CreateCampaignRequest } from "@/types/api";
import { llmBackendFixtures, llmMutationCampaignConfig, llmMutationCatalog, llmMutationSeed } from "@/test/llm-mutation-fixtures";

const fetcher = vi.fn();
const reply = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value });
const createdId = "60000000-0000-4000-8000-000000000001";
let validations: CampaignConfig[], created: CreateCampaignRequest[], starts: string[];
let failStart: boolean, oldServer: boolean, rejectValidation: boolean;
let validationCode: string, validationStatus: number;
function Destination() { return <h1>Opened campaign {useParams().id}</h1>; }
function next() { fireEvent.click(screen.getByRole("button", { name: "Next" })); }
beforeEach(() => {
    validations = []; created = []; starts = []; failStart = true; oldServer = false; rejectValidation = false;
    validationCode = "INVALID_CONFIG"; validationStatus = 422;
    fetcher.mockReset().mockImplementation(async (url: string, init: RequestInit = {}) => {
        if (url === "/api/v1/llm/backends") return oldServer ? reply({ error: "NOT_FOUND", message: "Profiles unavailable", request_id: "legacy-profiles" }, 404) : reply({ backends: llmBackendFixtures });
        if (url.includes("/recordings?")) return reply([llmMutationSeed]);
        if (url === "/api/v1/catalog/mutations") return reply(llmMutationCatalog);
        if (url.endsWith("/validate")) {
            const config = JSON.parse(String(init.body)) as CampaignConfig; validations.push(config);
            if (rejectValidation) return reply({ error: validationCode, message: "LLM preparation or profile rejected", request_id: "llm-validation" }, validationStatus);
            if (config.mutations.llm?.enabled) config.mutations.llm = { ...config.mutations.llm, max_targets: config.mutations.llm.max_targets || 8, max_payloads: config.mutations.llm.max_payloads || 16, timeout_sec: config.mutations.llm.timeout_sec || 120 };
            return reply(config);
        }
        if (url === "/api/v1/campaigns" && init.method === "POST") { created.push(JSON.parse(String(init.body))); return campaignCommandResponse({ ...creationFixture, resource_id: createdId }); }
        if (url === `/api/v1/campaigns/${createdId}`) return reply({ ...campaignFixture, id: createdId, status: "CREATED" });
        if (url.endsWith("/start")) { starts.push(url); return failStart ? reply({ error: "START_FAILED", message: "LLM mutation provider is unavailable", request_id: "llm-start" }, 400) : campaignCommandResponse(campaignCommandFixture); }
        throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());

// Actual query hooks and API clients preserve one acknowledged campaign across start failures.
it("reviews normalized budgets and the selected profile, then retries failed preparation without recreating a campaign", async () => {
    render(<Routes><Route path="campaigns/new" element={<CampaignCreatePage />} /><Route path="campaigns/:id" element={<Destination />} /></Routes>, { initialEntries: ["/ui/campaigns/new"] });
    await screen.findByLabelText("Campaign name"); fireEvent.change(screen.getByLabelText("Campaign name"), { target: { value: "Prepared JSON payloads" } });
    fireEvent.click(screen.getByRole("checkbox", { name: new RegExp(llmMutationSeed.id) })); next();
    await screen.findByRole("option", { name: /local-json/ }); fireEvent.change(screen.getByRole("combobox", { name: "Campaign LLM provider profile" }), { target: { value: "local-json" } }); next();
    fireEvent.click(await screen.findByRole("checkbox", { name: "Enable LLM mutations" }));
    fireEvent.change(screen.getByLabelText("LLM mutation json string fields"), { target: { value: "33" } }); next();
    expect(screen.getByRole("heading", { name: /Step 3 of 6/ })).toBeInTheDocument(); expect(validations).toHaveLength(0);
    fireEvent.change(screen.getByLabelText("LLM mutation json string fields"), { target: { value: "0" } });
    fireEvent.change(screen.getByLabelText("LLM mutation generated payloads"), { target: { value: "32" } });
    fireEvent.change(screen.getByLabelText("LLM mutation preparation timeout (seconds)"), { target: { value: "300" } });
    fireEvent.click(screen.getByRole("button", { name: "Back" })); expect(screen.getByRole("combobox", { name: "Campaign LLM provider profile" })).toHaveValue("local-json"); next();
    expect(screen.getByLabelText("LLM mutation generated payloads")).toHaveValue(32); next(); next();
    fireEvent.click(screen.getByRole("button", { name: "Review configuration" }));
    await screen.findByRole("region", { name: "Validated campaign review" }); expect(screen.getByLabelText("Reviewed LLM mutation settings")).toHaveTextContent("before any target traffic");
    expect(screen.getByLabelText("Validated campaign configuration")).toHaveTextContent('"max_targets": 8');
    expect(screen.getByText("LLM provider profile:", { exact: false })).toHaveTextContent("local-json");
    expect(created).toHaveLength(0); expect(starts).toHaveLength(0);
    fireEvent.click(screen.getByRole("button", { name: "Create and Start" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Startup preparation failed."); expect(screen.getByRole("alert")).toHaveTextContent("START_FAILED"); expect(screen.getByRole("alert")).toHaveTextContent("llm-start");
    expect(created).toHaveLength(1); expect(starts).toEqual([`/api/v1/campaigns/${createdId}/start`]);
    expect(created[0]!.config).toMatchObject({ llm_backend: "local-json", mutations: { llm: { enabled: true, max_targets: 8, max_payloads: 32, timeout_sec: 300 } } });
    expect(created[0]!.config.mutations).not.toHaveProperty("llm_operators"); expect(created[0]!.config).not.toHaveProperty("base_url");
    failStart = false; fireEvent.click(screen.getByRole("button", { name: "Retry Start" })); await screen.findByRole("heading", { name: `Opened campaign ${createdId}` });
    expect(created).toHaveLength(1); expect(starts).toHaveLength(2); expect(starts.every(url => url === `/api/v1/campaigns/${createdId}/start`)).toBe(true);
    expect(fetcher.mock.calls.every(([url]) => ["/api/v1/llm/backends", "/api/v1/catalog/mutations", "/api/v1/campaigns/validate", "/api/v1/campaigns", `/api/v1/campaigns/${createdId}`, `/api/v1/campaigns/${createdId}/start`, `/api/v1/operations/${campaignCommandFixture.id}`].includes(url) || url.startsWith("/api/v1/recordings?"))).toBe(true);
});

function edit(config: CampaignConfig, onSubmit = vi.fn()) {
    const view = render(<CampaignConfigForm initialName="Saved LLM campaign" initialRecordingIDs={[llmMutationSeed.id]} initialConfig={config} recordings={[llmMutationSeed]} submitLabel="Save Changes" isPending={false} onSubmit={onSubmit} />, { initialEntries: ["/ui"] });
    return { ...view, onSubmit };
}

// Server profile lookup errors never switch the campaign to a different provider.
it.each([["INVALID_LLM_BACKEND", 422], ["LLM_BACKEND_UNKNOWN", 422], ["LLM_BACKEND_DISABLED", 503], ["LLM_BACKEND_UNAVAILABLE", 503]] as const)("preserves the selected profile and limits after %s", async (code, status) => {
    rejectValidation = true; validationCode = code; validationStatus = status;
    const config = { ...llmMutationCampaignConfig, llm_backend: "local-json", mutations: { ...llmMutationCampaignConfig.mutations, llm: { enabled: true, max_targets: 8, max_payloads: 16, timeout_sec: 120 } } };
    const { onSubmit } = edit(config); await screen.findByRole("option", { name: /local-json/ });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" })); expect(await screen.findByRole("alert")).toHaveTextContent(code); expect(screen.getByRole("alert")).toHaveTextContent("llm-validation");
    expect(screen.getByRole("combobox", { name: "Campaign LLM provider profile" })).toHaveValue("local-json"); expect(screen.getByLabelText("LLM mutation generated payloads")).toHaveValue(16);
    expect(onSubmit).not.toHaveBeenCalled(); expect(validations[0]).toEqual(config);
    expect(fetcher.mock.calls.filter(([, init]) => init?.method === "POST")).toHaveLength(1);
});

it("preserves a saved profile and omits disabled budgets when an older backend cannot list profiles", async () => {
    oldServer = true;
    const config = { ...llmMutationCampaignConfig, llm_backend: "saved-remote", mutations: { ...llmMutationCampaignConfig.mutations, llm: { enabled: false, max_targets: 0, timeout_sec: 0 } } };
    const { onSubmit } = edit(config); await screen.findByRole("alert");
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" })); await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
    const expected = { ...config, mutations: { ...config.mutations, llm: { enabled: false } } };
    expect(onSubmit.mock.calls[0]![0].config).toEqual(expected); expect(validations[0]).toEqual(expected);
    expect(fetcher.mock.calls.filter(([, init]) => init?.method === "POST")).toHaveLength(1);
});

it("clears disabled preparation budgets and preserves other mutations during validation and save", async () => {
    const config = { ...llmMutationCampaignConfig, llm_backend: "local-json", mutations: { ...llmMutationCampaignConfig.mutations, llm: { enabled: true, max_targets: 32, max_payloads: 32, timeout_sec: 300 } } };
    const { onSubmit } = edit(config); fireEvent.click(await screen.findByRole("checkbox", { name: "Enable LLM mutations" }));
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" })); await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
    expect(validations[0]).toEqual({ ...config, mutations: { ...config.mutations, llm: { enabled: false } } });
    expect(onSubmit.mock.calls[0]![0].config).toEqual(validations[0]);
});

it("blocks invalid budgets locally and preserves the draft and request ID after server validation errors", async () => {
    const config = { ...llmMutationCampaignConfig, mutations: { ...llmMutationCampaignConfig.mutations, llm: { enabled: true, max_targets: 1.5 } } };
    const { container, onSubmit } = edit(config); await screen.findByRole("option", { name: /local-json/ });
    fireEvent.submit(container.querySelector("form")!); expect(validations).toHaveLength(0); expect(onSubmit).not.toHaveBeenCalled();
    fireEvent.change(screen.getByLabelText("LLM mutation json string fields"), { target: { value: "1" } }); rejectValidation = true;
    fireEvent.submit(container.querySelector("form")!); await screen.findByText(/llm-validation/);
    expect(screen.getByLabelText("LLM mutation json string fields")).toHaveValue(1); expect(onSubmit).not.toHaveBeenCalled();
    rejectValidation = false; fireEvent.submit(container.querySelector("form")!); await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
    expect(onSubmit.mock.calls[0]![0].config.mutations.llm).toEqual({ enabled: true, max_targets: 1 });
});

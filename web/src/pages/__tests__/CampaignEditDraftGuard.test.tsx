import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, Link, Outlet, RouterProvider } from "react-router-dom";
import { createTestQueryClient } from "@/test/test-utils";
import { campaignFixture, recordingFixture } from "@/test/api-fixtures";
import { defaultCampaignConfig } from "@/utils/campaignConfig";
import type { Campaign, CampaignConfigSnapshot, UpdateCampaignRequest } from "@/types/api";
import { queryKeys } from "@/hooks/queries";
import CampaignEditPage from "../CampaignEditPage";

const firstRevision = "a".repeat(64);
const nextRevision = "b".repeat(64);
let dispose: (() => void) | undefined;
afterEach(() => { cleanup(); dispose?.(); dispose = undefined; vi.unstubAllGlobals(); });

function deferred<T>() {
    let resolve!: (value: T) => void;
    const promise = new Promise<T>((done) => { resolve = done; });
    return { promise, resolve };
}
function unload() {
    const event = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(event);
    return event.defaultPrevented;
}
function show({ pending = false, validationPending = false, emptyTarget = false, reject = false, legacy = false, masked = false, omitAck = false, normalizeSaved = false, storedSecret = false } = {}) {
    let saved: Campaign = { ...campaignFixture, name: "Saved campaign", status: "CREATED", recording_ids: [recordingFixture.id], recording_revision: firstRevision };
    let settings: CampaignConfigSnapshot = {
        ...structuredClone(defaultCampaignConfig), config_revision: legacy ? undefined : firstRevision,
        target: { base_url: emptyTarget ? "" : "https://saved.test" },
        anomaly: { ...defaultCampaignConfig.anomaly, regex_patterns: [" raw saved regex "] },
        baseline: { max_age_seconds: 123 },
        mutations: { ...defaultCampaignConfig.mutations, ...(storedSecret ? { auth_hmac_key: "synthetic-stored-secret" } : {}) },
    };
    let acknowledgement: Campaign & { config_revision?: string };
    const response = deferred<Response>();
    const validation = deferred<Response>();
    const readGate = deferred<void>();
    let pauseReads = false;
    const writes = vi.fn<(request: UpdateCampaignRequest, signal?: AbortSignal | null) => void>();
    const validate = vi.fn();
    const fetcher = vi.fn(async (url: string, init: RequestInit = {}) => {
        const path = new URL(url, "http://localhost").pathname;
        if (path === `/api/v1/campaigns/${saved.id}/config`) {
            if (pauseReads) await readGate.promise;
            return Response.json(masked ? { ...settings, mutations: { ...settings.mutations, auth_hmac_key: settings.mutations.auth_hmac_key ? "••••••••" : undefined, auth_confusion_key: settings.mutations.auth_confusion_key ? "••••••••" : undefined } } : settings);
        }
        if (path === `/api/v1/campaigns/${saved.id}`) {
            if (init.method !== "POST") {
                if (pauseReads) await readGate.promise;
                return Response.json(saved);
            }
            const request = JSON.parse(String(init.body)) as UpdateCampaignRequest;
            writes(request, init.signal);
            if (reject) return Response.json({ error: "CAMPAIGN_CONFIG_CHANGED", message: "Changed", request_id: "synthetic" }, { status: 409 });
            if (request.config) settings = { ...request.config, mutations: { ...request.config.mutations,
                auth_hmac_key: request.config.mutations.auth_hmac_key === "••••••••" ? settings.mutations.auth_hmac_key : request.config.mutations.auth_hmac_key,
                auth_confusion_key: request.config.mutations.auth_confusion_key === "••••••••" ? settings.mutations.auth_confusion_key : request.config.mutations.auth_confusion_key,
                ...(normalizeSaved ? { max_body_len: 8192 } : {}),
            }, config_revision: nextRevision };
            saved = { ...saved, name: request.name ?? saved.name, recording_ids: request.recording_ids ?? saved.recording_ids, recording_revision: request.recording_ids ? nextRevision : saved.recording_revision };
            acknowledgement = { ...saved, ...(request.config && !omitAck ? { config_revision: nextRevision } : {}) };
            return pending && writes.mock.calls.length === 1 ? response.promise : Response.json(acknowledgement);
        }
        if (path.endsWith("/validate")) {
            validate(init.signal);
            return validationPending ? validation.promise : Response.json(JSON.parse(String(init.body)));
        }
        if (path === "/api/v1/recordings") return Response.json([recordingFixture]);
        if (path === "/api/v1/llm/backends") return Response.json({ backends: [] });
        if (path.includes("/catalog/")) return Response.json({ categories: [] });
        throw new Error(`Unexpected synthetic request: ${path}`);
    });
    vi.stubGlobal("fetch", fetcher);
    const client = createTestQueryClient();
    const router = createMemoryRouter([{ element: <><Link to="/elsewhere">Other page</Link><Outlet /></>, children: [
        { path: "/campaigns/:id/edit", element: <CampaignEditPage /> },
        { path: "/campaigns/:id", element: <h1>Campaign details</h1> },
        { path: "/elsewhere", element: <h1>Other destination</h1> },
    ] }], { initialEntries: ["/elsewhere", `/campaigns/${saved.id}/edit`] });
    render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>);
    dispose = () => { router.dispose(); client.clear(); };
    return { client, router, writes, validate, fetcher,
        finish: () => response.resolve(Response.json(acknowledgement)),
        finishValidation: () => validation.resolve(Response.json(settings)),
        setServerConfig: (next: CampaignConfigSnapshot) => { settings = next; },
        pauseReads: () => { pauseReads = true; },
        resumeReads: () => { pauseReads = false; readGate.resolve(undefined); },
        settings: () => settings,
    };
}

it("protects dirty routes and Back, keeps the draft on Stay, and confirms discard without saving", async () => {
    const { router, writes } = show();
    fireEvent.change(await screen.findByLabelText("Campaign name"), { target: { value: "Unsaved" } });
    expect(unload()).toBe(true);
    fireEvent.click(screen.getByRole("link", { name: "Back to campaign" }));
    fireEvent.click(await screen.findByRole("button", { name: "Stay" }));
    expect(screen.getByLabelText("Campaign name")).toHaveValue("Unsaved");
    await act(async () => { await router.navigate(-1); });
    fireEvent.click(await screen.findByRole("button", { name: "Leave page" }));
    expect(await screen.findByRole("heading", { name: "Other destination" })).toBeVisible();
    expect(writes).not.toHaveBeenCalled();
    expect(unload()).toBe(false);
});

it("keeps newly saved regex patterns and their raw text when editing another setting after Stay", async () => {
    const { finish, writes } = show({ pending: true });
    await screen.findByLabelText("Campaign name");
    fireEvent.change(screen.getByLabelText("Regex Patterns (one per line)"), { target: { value: "  new pattern  \n second " } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(writes).toHaveBeenCalledOnce());
    fireEvent.click(screen.getByRole("link", { name: "Other page" }));
    await screen.findByRole("dialog", { name: "Leave this form?" });
    await act(async () => finish());
    await waitFor(() => expect(screen.getByRole("button", { name: "Save Changes" })).toBeEnabled());
    fireEvent.click(screen.getByRole("button", { name: "Stay" }));
    expect(screen.getByLabelText("Regex Patterns (one per line)")).toHaveValue("  new pattern  \n second ");
    expect(unload()).toBe(false);
    fireEvent.change(screen.getByLabelText("Target base URL"), { target: { value: "https://next.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(writes).toHaveBeenCalledTimes(2));
    expect(writes.mock.calls[1]![0]).toMatchObject({ expected_config_revision: nextRevision, config: { anomaly: { regex_patterns: ["new pattern", "second"] }, baseline: { max_age_seconds: 123 } } });
    expect(await screen.findByRole("heading", { name: "Campaign details" })).toBeVisible();
});

it("keeps the acknowledged revision instead of adopting stale or foreign config reads", async () => {
    const { client, finish, writes, settings, setServerConfig } = show({ pending: true });
    const old = structuredClone(settings());
    fireEvent.change(await screen.findByLabelText("Target base URL"), { target: { value: "https://acknowledged.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(writes).toHaveBeenCalledOnce());
    const accepted = structuredClone(settings());
    fireEvent.click(screen.getByRole("link", { name: "Other page" }));
    await screen.findByRole("dialog", { name: "Leave this form?" });
    await act(async () => finish());
    await waitFor(() => expect(screen.getByRole("button", { name: "Save Changes" })).toBeEnabled());
    fireEvent.click(screen.getByRole("button", { name: "Stay" }));
    fireEvent.change(screen.getByLabelText("Target base URL"), { target: { value: "https://next.test" } });
    for (const unrelated of [old, { ...accepted, config_revision: "c".repeat(64), limits: { ...accepted.limits, max_tests: 42 } }]) {
        setServerConfig(unrelated);
        await act(async () => { await client.refetchQueries({ queryKey: queryKeys.campaigns.config(campaignFixture.id) }); });
        fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
        expect(await screen.findByText(/This campaign changed on the server/)).toBeVisible();
        expect(writes).toHaveBeenCalledOnce();
        expect(screen.getByLabelText("Target base URL")).toHaveValue("https://next.test");
    }
    setServerConfig(accepted);
    await act(async () => { await client.refetchQueries({ queryKey: queryKeys.campaigns.config(campaignFixture.id) }); });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(writes).toHaveBeenCalledTimes(2));
    expect(writes.mock.calls[1]![0].expected_config_revision).toBe(nextRevision);
});

it("keeps a legacy editor without an initial revision read-only for config writes after a matching refresh", async () => {
    const { client, writes, settings, setServerConfig } = show({ legacy: true });
    await screen.findByLabelText("Target base URL");
    setServerConfig({ ...settings(), config_revision: firstRevision });
    await act(async () => { await client.refetchQueries({ queryKey: queryKeys.campaigns.config(campaignFixture.id) }); });
    fireEvent.change(screen.getByLabelText("Target base URL"), { target: { value: "https://draft.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    expect(await screen.findByText(/did not provide a configuration revision/)).toBeVisible();
    expect(writes).not.toHaveBeenCalled();
    expect(unload()).toBe(true);
});

it("treats fallback target as clean, detects raw regex and selection edits, and permits section navigation", async () => {
    const { router } = show({ emptyTarget: true });
    await screen.findByLabelText("Campaign name");
    expect(screen.getByLabelText("Target base URL")).toHaveValue("https://example.test:443");
    expect(unload()).toBe(false);
    fireEvent.change(screen.getByLabelText("Regex Patterns (one per line)"), { target: { value: " raw saved regex \n" } });
    expect(unload()).toBe(true);
    fireEvent.click(screen.getByRole("link", { name: /Detectors/ }));
    await waitFor(() => expect(router.state.location.hash).toBe("#campaign-edit-detectors"));
    expect(screen.queryByRole("dialog")).toBeNull();
    fireEvent.change(screen.getByLabelText("Regex Patterns (one per line)"), { target: { value: " raw saved regex " } });
    expect(unload()).toBe(false);
    fireEvent.click(screen.getByRole("checkbox", { name: /recording-1/ }));
    expect(unload()).toBe(true);
    fireEvent.click(screen.getByRole("checkbox", { name: /recording-1/ }));
    expect(unload()).toBe(false);
});

it.each([false, true])("allows a normal acknowledged save or semantic no-op without its own warning (no-op=%s)", async (noop) => {
    const { writes } = show();
    fireEvent.change(await screen.findByLabelText("Campaign name"), { target: { value: noop ? " Saved campaign " : "Saved new name" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    expect(await screen.findByRole("heading", { name: "Campaign details" })).toBeVisible();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(writes).toHaveBeenCalledTimes(noop ? 0 : 1);
});

it("allows an already matching config save as a no-op without blocking its redirect", async () => {
    const { client, writes, settings, setServerConfig } = show();
    fireEvent.change(await screen.findByLabelText("Target base URL"), { target: { value: "https://already-saved.test" } });
    setServerConfig({ ...settings(), config_revision: nextRevision, target: { base_url: "https://already-saved.test" } });
    await act(async () => { await client.refetchQueries({ queryKey: queryKeys.campaigns.config(campaignFixture.id) }); });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    expect(await screen.findByRole("heading", { name: "Campaign details" })).toBeVisible();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(writes).not.toHaveBeenCalled();
});

it("aborts only draft validation after a confirmed departure and fences its late response", async () => {
    const { validate, finishValidation, writes } = show({ validationPending: true });
    fireEvent.change(await screen.findByLabelText("Target base URL"), { target: { value: "https://draft.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(validate).toHaveBeenCalledOnce());
    const signal = validate.mock.calls[0]![0] as AbortSignal;
    fireEvent.click(screen.getByRole("link", { name: "Other page" }));
    fireEvent.click(await screen.findByRole("button", { name: "Leave page" }));
    expect(await screen.findByRole("heading", { name: "Other destination" })).toBeVisible();
    expect(signal.aborted).toBe(true);
    await act(async () => finishValidation());
    expect(writes).not.toHaveBeenCalled();
});

it("keeps a rejected save dirty and preserves the original revision and unexposed fields", async () => {
    const { writes } = show({ reject: true });
    fireEvent.change(await screen.findByLabelText("Target base URL"), { target: { value: "https://draft.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    expect(await screen.findByText(/This campaign changed on the server/)).toBeVisible();
    expect(writes).toHaveBeenCalledOnce();
    expect(writes.mock.calls[0]![0]).toMatchObject({ expected_config_revision: firstRevision, config: { baseline: { max_age_seconds: 123 }, anomaly: { regex_patterns: [" raw saved regex "] } } });
    expect(unload()).toBe(true);
});

it("keeps a blocked departure as a user choice after Save succeeds and rebases only the acknowledged draft", async () => {
    const { finish, writes } = show({ pending: true });
    fireEvent.change(await screen.findByLabelText("Target base URL"), { target: { value: "https://draft.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(writes).toHaveBeenCalledOnce());
    fireEvent.click(screen.getByRole("link", { name: "Other page" }));
    await screen.findByRole("dialog", { name: "Leave this form?" });
    await act(async () => finish());
    await waitFor(() => expect(screen.getByRole("button", { name: "Save Changes" })).toBeEnabled());
    expect(screen.getByRole("dialog", { name: "Leave this form?" })).toBeVisible();
    expect(screen.queryByRole("heading", { name: "Campaign details" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Stay" }));
    expect(screen.getByLabelText("Target base URL")).toHaveValue("https://draft.test");
    expect(unload()).toBe(false);
    fireEvent.change(screen.getByLabelText("Target base URL"), { target: { value: "https://next.test" } });
    expect(unload()).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(writes).toHaveBeenCalledTimes(2));
    expect(writes.mock.calls[1]![0].expected_config_revision).toBe(nextRevision);
});

it("does not cancel or repeat the update when departure is confirmed while Save is pending", async () => {
    const { finish, writes } = show({ pending: true });
    fireEvent.change(await screen.findByLabelText("Campaign name"), { target: { value: "Sent name" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(writes).toHaveBeenCalledOnce());
    const signal = writes.mock.calls[0]![1];
    fireEvent.click(screen.getByRole("link", { name: "Other page" }));
    fireEvent.click(await screen.findByRole("button", { name: "Leave page" }));
    await screen.findByRole("heading", { name: "Other destination" });
    expect(signal?.aborted).not.toBe(true);
    await act(async () => finish());
    expect(writes).toHaveBeenCalledOnce();
    expect(screen.getByRole("heading", { name: "Other destination" })).toBeVisible();
});

it("keeps an in-validation departure blocked through a later save and honors Stay", async () => {
    const { finishValidation, writes } = show({ validationPending: true });
    fireEvent.change(await screen.findByLabelText("Target base URL"), { target: { value: "https://draft.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    fireEvent.click(screen.getByRole("link", { name: "Other page" }));
    await screen.findByRole("dialog", { name: "Leave this form?" });
    await act(async () => finishValidation());
    await waitFor(() => expect(writes).toHaveBeenCalledOnce());
    fireEvent.click(screen.getByRole("button", { name: "Stay" }));
    expect(screen.getByLabelText("Target base URL")).toHaveValue("https://draft.test");
    expect(unload()).toBe(false);
});

it("retains draft and guard while query data is temporarily unavailable and rejects a foreign config revision", async () => {
    const { client, settings, setServerConfig, writes, pauseReads, resumeReads } = show();
    fireEvent.change(await screen.findByLabelText("Campaign name"), { target: { value: "Private draft" } });
    fireEvent.change(screen.getByLabelText("Target base URL"), { target: { value: "https://draft.test" } });
    pauseReads();
    let reset!: Promise<void>;
    await act(async () => { reset = client.resetQueries({ queryKey: queryKeys.campaigns.all }); });
    await waitFor(() => expect(screen.queryByLabelText("Campaign name")).not.toBeVisible());
    expect(unload()).toBe(true);
    fireEvent.click(screen.getByRole("link", { name: "Other page" }));
    expect(await screen.findByRole("dialog", { name: "Leave this form?" })).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Stay" }));
    await act(async () => { resumeReads(); await reset; });
    expect(await screen.findByLabelText("Campaign name")).toHaveValue("Private draft");
    setServerConfig({ ...settings(), config_revision: nextRevision, limits: { ...settings().limits, max_tests: 500 } });
    await act(async () => { await client.refetchQueries({ queryKey: queryKeys.campaigns.config(campaignFixture.id) }); });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    expect(await screen.findByText(/This campaign changed on the server/)).toBeVisible();
    expect(writes).not.toHaveBeenCalled();
});


it.each(["JWT HMAC test key", "JWT confusion test key"])("uses the acknowledged revision for a second save after masked %s GET", async (label) => {
    const { finish, writes } = show({ pending: true, masked: true });
    await screen.findByLabelText("Campaign name");
    fireEvent.change(screen.getByLabelText(label), { target: { value: "synthetic-new-secret" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(writes).toHaveBeenCalledOnce());
    fireEvent.click(screen.getByRole("link", { name: "Other page" }));
    await screen.findByRole("dialog", { name: "Leave this form?" });
    await act(async () => finish());
    await waitFor(() => expect(screen.getByRole("button", { name: "Save Changes" })).toBeEnabled());
    fireEvent.click(screen.getByRole("button", { name: "Stay" }));
    expect(unload()).toBe(false);
    fireEvent.change(screen.getByLabelText("Target base URL"), { target: { value: "https://second-edit.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(writes).toHaveBeenCalledTimes(2));
    expect(writes.mock.calls[1]![0]).toMatchObject({ expected_config_revision: nextRevision });
});


it("rejects a foreign secret revision even when its public config is identical after masking", async () => {
    const { client, finish, writes, settings, setServerConfig } = show({ pending: true, masked: true, storedSecret: true });
    fireEvent.change(await screen.findByLabelText("Target base URL"), { target: { value: "https://first.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(writes).toHaveBeenCalledOnce());
    fireEvent.click(screen.getByRole("link", { name: "Other page" }));
    await screen.findByRole("dialog", { name: "Leave this form?" });
    await act(async () => finish());
    await waitFor(() => expect(screen.getByRole("button", { name: "Save Changes" })).toBeEnabled());
    fireEvent.click(screen.getByRole("button", { name: "Stay" }));
    setServerConfig({ ...settings(), config_revision: "c".repeat(64), mutations: { ...settings().mutations, auth_hmac_key: "synthetic-foreign-secret" } });
    await act(async () => { await client.refetchQueries({ queryKey: queryKeys.campaigns.config(campaignFixture.id) }); });
    fireEvent.change(screen.getByLabelText("Target base URL"), { target: { value: "https://second.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    expect(await screen.findByText(/This campaign changed on the server/)).toBeVisible();
    expect(writes).toHaveBeenCalledOnce();
});

it.each([false, true])("uses only an explicit update acknowledgement after normalization (missing ACK=%s)", async (omitAck) => {
    const { finish, writes } = show({ pending: true, masked: true, normalizeSaved: true, omitAck });
    fireEvent.change(await screen.findByLabelText("Target base URL"), { target: { value: "https://first.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(writes).toHaveBeenCalledOnce());
    fireEvent.click(screen.getByRole("link", { name: "Other page" }));
    await screen.findByRole("dialog", { name: "Leave this form?" });
    await act(async () => finish());
    await waitFor(() => expect(screen.getByRole("button", { name: "Save Changes" })).toBeEnabled());
    fireEvent.click(screen.getByRole("button", { name: "Stay" }));
    fireEvent.change(screen.getByLabelText("Target base URL"), { target: { value: "https://second.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    if (omitAck) {
        expect(await screen.findByText(/did not provide a configuration revision/)).toBeVisible();
        expect(writes).toHaveBeenCalledOnce();
        expect(unload()).toBe(true);
    } else {
        await waitFor(() => expect(writes).toHaveBeenCalledTimes(2));
        expect(writes.mock.calls[1]![0].expected_config_revision).toBe(nextRevision);
    }
});

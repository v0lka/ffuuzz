import { afterEach, expect, it, vi } from "vitest";
import { Route, Routes } from "react-router-dom";
import { act, fireEvent, render, screen, waitFor } from "@/test/test-utils";
import { apiFetch } from "@/api/client";
import { setAPIToken } from "@/api/access";
import Layout from "@/components/Layout";
import CampaignDetailPage from "@/pages/CampaignDetailPage";
import CampaignEditPage from "@/pages/CampaignEditPage";
import FindingDetailPage from "@/pages/FindingDetailPage";
import FindingsPage from "@/pages/FindingsPage";
import RecordingsPage from "@/pages/RecordingsPage";
import { GRPCObjectPage } from "@/pages/grpc/GRPCObjectPage";
import { downloadBlob } from "@/utils/download";
import { campaignFixture, recordingFixture } from "@/test/api-fixtures";
import { findingFixture } from "@/test/finding-fixtures";
import { grpcIDs, grpcOperation, grpcRecording, grpcRunCampaign, grpcStopOperation } from "@/test/grpc-fixtures";
import { findingReportId, llmReportFixture, reportCampaignId, reportId } from "@/test/llm-report-fixtures";
import { defaultCampaignConfig } from "@/utils/campaignConfig";

vi.mock("@/utils/download", () => ({ downloadBlob: vi.fn() }));

const original = "o".repeat(32);
const replacement = "n".repeat(32);

function show(path: string, route: string, page: React.ReactNode, read: (path: string, token: string, init?: RequestInit) => Response | Promise<Response>) {
    let token = original;
    setAPIToken(token);
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
        if (new Headers(init?.headers).get("Authorization") !== `Bearer ${token}`) {
            return Response.json({ error: "AUTHENTICATION_REQUIRED", message: "API token is required", request_id: "test" }, { status: 401 });
        }
        const pathname = new URL(url, "http://localhost").pathname;
        if (pathname === "/healthz") return Response.json({ status: "ok", db: "ok", time: "2026-10-16T10:00:00Z" });
        return read(pathname, token, init);
    }));
    render(<Routes><Route element={<Layout />}><Route path={route} element={page} /></Route></Routes>, { initialEntries: [`/ui${path}`] });
    return async () => {
        token = replacement;
        await act(async () => { expect((await apiFetch("/api/v1/traffic/activity")).status).toBe(401); });
        await screen.findByRole("button", { name: "API token required" });
    };
}

async function restore() {
    fireEvent.change(screen.getByLabelText("API token"), { target: { value: replacement } });
    await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Check and apply" })); });
    await screen.findByRole("button", { name: "API access: token set" });
}

afterEach(() => { setAPIToken(""); vi.unstubAllGlobals(); vi.clearAllMocks(); });

it("drops late report cancellation content after reauthentication even when the new read returns 404", async () => {
    let deliverCancel!: (response: Response) => void, deliverRead!: () => void;
    const cancel = new Promise<Response>(resolve => { deliverCancel = resolve; });
    const fresh = new Promise<void>(resolve => { deliverRead = resolve; });
    const reportPath = `/llm-reports/${reportId}`, content = "OLD PROTECTED REPORT CONTENT";
    const campaign = { ...campaignFixture, id: reportCampaignId, status: "CREATED" };
    const revoke = show(`/campaigns/${reportCampaignId}?tab=reports&llm_report=${reportId}`, "/campaigns/:id", <CampaignDetailPage />, async (url, token) => {
        if (url.endsWith(`${reportPath}/cancel`)) return cancel;
        if (url.endsWith(`/campaigns/${reportCampaignId}`)) return Response.json(campaign);
        if (url.endsWith("/config")) return Response.json(defaultCampaignConfig);
        if (url.endsWith(reportPath)) {
            if (token === original) return Response.json({ ...llmReportFixture, status: "running", content: undefined, finished_at: undefined });
            await fresh;
            return Response.json({ error: "NOT_FOUND", message: "Report not found under replacement token", request_id: "test" }, { status: 404 });
        }
        return Response.json([]);
    });
    fireEvent.click(await screen.findByRole("button", { name: "Cancel LLM report" }));
    await screen.findByRole("button", { name: "Cancelling report…" });
    await revoke();
    await restore();
    await screen.findByRole("region", { name: "Selected LLM report" });
    await act(async () => deliverCancel(Response.json({ ...llmReportFixture, content })));
    expect(screen.queryByText(content)).toBeNull();
    await act(async () => deliverRead());
    await screen.findByText(/Report not found under replacement token/);
    expect(screen.queryByText(content)).toBeNull();
});

it("keeps the original report request across reauthentication without authorizing another model call", async () => {
    const posts: RequestInit[] = [];
    const campaign = { ...campaignFixture, id: reportCampaignId, status: "CREATED" };
    const revoke = show(`/campaigns/${reportCampaignId}?tab=reports`, "/campaigns/:id", <CampaignDetailPage />, (url, _token, init) => {
        if (url.endsWith("/llm-reports") && init?.method === "POST") {
            posts.push(init);
            if (posts.length === 1) throw new TypeError("Report response lost after admission");
            if (posts.length === 2) return Response.json({ error: "AUTHENTICATION_REQUIRED", message: "API token is required", request_id: "test" }, { status: 401 });
            return Response.json(llmReportFixture, { status: 202 });
        }
        if (url.endsWith(`/campaigns/${reportCampaignId}`)) return Response.json(campaign);
        if (url.endsWith("/config")) return Response.json(defaultCampaignConfig);
        if (url.endsWith(reportId)) return Response.json(llmReportFixture);
        return Response.json([]);
    });
    fireEvent.click(await screen.findByRole("button", { name: "New LLM report" }));
    fireEvent.change(screen.getByLabelText("Report scope"), { target: { value: "selected" } });
    fireEvent.change(screen.getByLabelText("Finding IDs"), { target: { value: findingReportId } });
    fireEvent.click(screen.getByRole("button", { name: "Generate LLM report" }));
    expect(await screen.findByRole("button", { name: "Start a new report request" })).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "Retry the same report request" }));
    await screen.findByRole("button", { name: "API token required" });

    await revoke();
    await restore();
    fireEvent.click(await screen.findByRole("button", { name: "New LLM report" }));
    expect(screen.getByRole("button", { name: "Start a new report request" })).toBeDisabled();
    expect(posts).toHaveLength(2);
    fireEvent.click(screen.getByRole("button", { name: "Retry the same report request" }));
    await screen.findByRole("region", { name: "Report text" });
    expect(posts).toHaveLength(3);
    for (const post of posts.slice(1)) {
        expect(post.body).toBe(posts[0]?.body);
        expect(new Headers(post.headers).get("Idempotency-Key")).toBe(new Headers(posts[0]?.headers).get("Idempotency-Key"));
    }
    expect(new Headers(posts[2]?.headers).get("Authorization")).toBe(`Bearer ${replacement}`);
});

it("drops a late cURL reply after access is revoked and permits a fresh export", async () => {
    let deliver!: (response: Response) => void;
    const pending = new Promise<Response>(resolve => { deliver = resolve; });
    const writeText = vi.fn().mockResolvedValue(undefined);
    vi.stubGlobal("navigator", { clipboard: { writeText } });
    const command = "curl -H 'Authorization: Bearer synthetic' https://target.test";
    const reply = () => Response.json({ request_id: "test", shell: "posix", command, limitations: [] });
    const revoke = show("/findings/finding-1", "/findings/:id", <FindingDetailPage />, (path, token) => {
        if (path.endsWith("/curl")) return token === original ? pending : reply();
        return Response.json(path.endsWith("/finding-1") ? findingFixture : []);
    });
    fireEvent.click(await screen.findByRole("tab", { name: "Reproduction" }));
    fireEvent.click(screen.getByRole("button", { name: "Copy cURL" }));
    await revoke();
    await act(async () => deliver(reply()));
    expect(writeText).not.toHaveBeenCalled();

    await restore();
    fireEvent.click(await screen.findByRole("button", { name: "Copy cURL" }));
    await screen.findByText("cURL copied to clipboard.");
    expect(writeText).toHaveBeenCalledExactlyOnceWith(command);
});

it("releases an interrupted findings export so a fresh download can start", async () => {
    let deliver!: (response: Response) => void;
    const pending = new Promise<Response>(resolve => { deliver = resolve; });
    let oldSignal: AbortSignal | null | undefined;
    const reply = () => Response.json({ format: "json", mime_type: "application/json", content: "[]", redacted: true });
    const revoke = show("/findings", "/findings", <FindingsPage />, (path, token, init) => {
        if (!path.endsWith("/findings/export")) return Response.json([]);
        if (token === replacement) return reply();
        oldSignal = init?.signal;
        return pending;
    });
    fireEvent.click(await screen.findByRole("button", { name: "Export findings" }));
    fireEvent.click(screen.getByRole("button", { name: "Download findings batch" }));
    await waitFor(() => expect(oldSignal).toBeInstanceOf(AbortSignal));
    await revoke();
    await restore();
    expect(oldSignal?.aborted).toBe(true);
    expect(await screen.findByText(/API access changed/)).toBeVisible();
    expect(screen.getByRole("button", { name: "Done" })).toBeEnabled();
    expect(downloadBlob).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Download findings batch" }));
    await waitFor(() => expect(downloadBlob).toHaveBeenCalledOnce());
    await act(async () => deliver(reply()));
    expect(downloadBlob).toHaveBeenCalledOnce();
});

it.each([
    { protocol: "HTTP", base: "/campaigns", row: { ...campaignFixture, status: "FINISHED" }, page: <CampaignDetailPage /> },
    { protocol: "gRPC", base: "/grpc/campaigns", row: grpcRunCampaign, page: <GRPCObjectPage kind="campaign" /> },
])("keeps $protocol report options while the campaign reloads after authentication", async ({ base, row, page }) => {
    let deliver!: (response: Response) => void;
    const pending = new Promise<Response>(resolve => { deliver = resolve; });
    const path = `${base}/${row.id}`;
    const report = vi.fn((_init?: RequestInit) => new Response("report"));
    const revoke = show(path, `${base}/:id`, page, (url, token, init) => {
        if (url === `/api/v1${path}`) return token === original ? Response.json(row) : pending;
        if (url === `/api/v1${path}/report`) return report(init);
        return Response.json(url.endsWith("/config") ? defaultCampaignConfig : []);
    });
    fireEvent.click(await screen.findByRole("button", { name: "Export report" }));
    const format = screen.getByLabelText("Report format");
    fireEvent.change(format, { target: { value: "markdown" } });
    fireEvent.change(screen.getByLabelText("Report template"), { target: { value: "technical" } });

    // Hold the fresh resource response so the page must go through its loading state.
    await revoke();
    await restore();
    expect(format).not.toBeVisible();
    expect(screen.queryByRole("dialog", { name: "Export campaign report" })).toBeNull();
    expect(report).not.toHaveBeenCalled();
    await act(async () => deliver(Response.json(row)));

    expect(await screen.findByRole("dialog", { name: "Export campaign report" })).toBeVisible();
    expect(screen.getByLabelText("Report format")).toBe(format);
    expect(format).toHaveValue("markdown");
    expect(screen.getByLabelText("Report template")).toHaveValue("technical");
    fireEvent.click(screen.getByRole("button", { name: "Download report" }));
    await waitFor(() => expect(downloadBlob).toHaveBeenCalledOnce());
    expect(report).toHaveBeenCalledOnce();
    const request = report.mock.calls[0]![0]!;
    expect(JSON.parse(String(request.body))).toMatchObject({ format: "markdown", preset: "technical" });
    expect(new Headers(request.headers).get("Authorization")).toBe(`Bearer ${replacement}`);
});

it("reuses an unknown gRPC Replay key after the card reloads under the new token", async () => {
    let deliver!: (response: Response) => void;
    const pending = new Promise<Response>(resolve => { deliver = resolve; });
    const path = `/grpc/recordings/${grpcIDs.recording}`;
    const replay = vi.fn(async (_init?: RequestInit): Promise<Response> => {
        if (replay.mock.calls.length === 1) throw new TypeError("Connection dropped after admission");
        return Response.json(grpcOperation, { status: 202 });
    });
    const revoke = show(path, "/grpc/recordings/:id", <GRPCObjectPage kind="recording" />, (url, token, init) => {
        if (url === `/api/v1${path}`) return token === original ? Response.json(grpcRecording) : pending;
        if (url === `/api/v1${path}/replay`) return replay(init);
        return Response.json(grpcOperation);
    });
    const button = await screen.findByRole("button", { name: "Replay saved gRPC recording" });
    const input = screen.getByLabelText("Replay recording schema override");
    fireEvent.change(input, { target: { value: grpcIDs.schema } });
    fireEvent.click(button);
    await screen.findByText(/Retrying unchanged input reuses the same request key/);

    await revoke();
    await restore();
    expect(await screen.findByText("Loading gRPC recording…")).toBeVisible();
    expect(screen.queryByRole("button", { name: "Replay saved gRPC recording" })).toBeNull();
    expect(replay).toHaveBeenCalledOnce();
    await act(async () => deliver(Response.json(grpcRecording)));

    const retry = await screen.findByRole("button", { name: "Replay saved gRPC recording" });
    expect(screen.getByLabelText("Replay recording schema override")).toHaveValue(grpcIDs.schema);
    fireEvent.click(retry);
    await screen.findByRole("region", { name: "gRPC operation" });
    expect(replay).toHaveBeenCalledTimes(2);
    const [before, after] = replay.mock.calls.map(([init]) => init!);
    expect(after!.body).toBe(before!.body);
    expect(JSON.parse(String(after!.body))).toMatchObject({ schema_id: grpcIDs.schema, request_key: expect.any(String) });
    expect(new Headers(after!.headers).get("Authorization")).toBe(`Bearer ${replacement}`);
});

it("keeps the accepted gRPC Stop receipt without resubmitting it after reauthentication", async () => {
    let deliver!: (response: Response) => void;
    const pending = new Promise<Response>(resolve => { deliver = resolve; });
    const path = `/grpc/campaigns/${grpcIDs.campaign}`;
    const campaign = { ...grpcRunCampaign, status: "RUNNING" };
    const stop = vi.fn(() => Response.json(grpcStopOperation, { status: 202 }));
    const revoke = show(path, "/grpc/campaigns/:id", <GRPCObjectPage kind="campaign" />, (url, token) => {
        if (url === `/api/v1${path}`) return token === original ? Response.json(campaign) : pending;
        if (url === `/api/v1${path}/stop`) return stop();
        return Response.json(grpcStopOperation);
    });
    fireEvent.click(await screen.findByRole("button", { name: "Stop gRPC campaign" }));
    await screen.findByRole("region", { name: "gRPC operation" });
    await revoke();
    await restore();
    expect(await screen.findByText("Loading gRPC campaign…")).toBeVisible();
    await act(async () => deliver(Response.json({ ...campaign, status: "STOPPED" })));
    expect(await screen.findByRole("region", { name: "gRPC operation" })).toHaveTextContent(grpcIDs.operation);
    expect(stop).toHaveBeenCalledOnce();
});

it("aborts a recordings export on authentication loss and allows another download", async () => {
    let deliver!: (response: Response) => void;
    const pending = new Promise<Response>(resolve => { deliver = resolve; });
    let oldSignal: AbortSignal | null | undefined;
    const reply = () => new Response("[]");
    const revoke = show("/recordings", "/recordings", <RecordingsPage />, (path, token, init) => {
        if (path.endsWith("/recordings/export")) {
            if (token === replacement) return reply();
            oldSignal = init?.signal;
            return pending;
        }
        return Response.json(path.endsWith("/recordings") ? [recordingFixture] : []);
    });
    const button = await screen.findByRole("button", { name: "Export" });
    await waitFor(() => expect(button).toBeEnabled());
    fireEvent.click(button);
    await waitFor(() => expect(oldSignal).toBeInstanceOf(AbortSignal));
    await revoke();
    await restore();
    expect(oldSignal?.aborted).toBe(true);
    const retry = await screen.findByRole("button", { name: "Export" });
    await waitFor(() => expect(retry).toBeEnabled());
    fireEvent.click(retry);
    await waitFor(() => expect(downloadBlob).toHaveBeenCalledOnce());
    await act(async () => deliver(reply()));
    expect(downloadBlob).toHaveBeenCalledOnce();
});

it("keeps a campaign draft hidden and disabled until the same campaign reloads", async () => {
    let deliver!: (response: Response) => void;
    const pending = new Promise<Response>(resolve => { deliver = resolve; });
    const campaign = { ...campaignFixture, name: "Saved campaign", status: "CREATED", recording_ids: [recordingFixture.id] };
    const config = { ...defaultCampaignConfig, target: { base_url: "https://saved.test" } };
    const revoke = show("/campaigns/campaign-1/edit", "/campaigns/:id/edit", <CampaignEditPage />, (path, token) => {
        if (path.endsWith("/campaign-1/config")) return token === original ? Response.json(config) : pending;
        if (path.endsWith("/campaign-1")) return Response.json(campaign);
        return Response.json(path.endsWith("/recordings") ? [recordingFixture] : []);
    });
    const name = await screen.findByLabelText("Campaign name");
    fireEvent.change(name, { target: { value: "Unsaved edit" } });
    fireEvent.change(screen.getByLabelText("Target base URL"), { target: { value: "https://draft.test" } });
    await revoke();
    await restore();
    expect(name).not.toBeVisible();
    expect(name).toBeDisabled();
    await act(async () => deliver(Response.json(config)));
    await screen.findByRole("heading", { name: "Edit Campaign" });
    expect(screen.getByLabelText("Campaign name")).toBe(name);
    expect(name).toHaveValue("Unsaved edit");
    expect(screen.getByLabelText("Target base URL")).toHaveValue("https://draft.test");
});

it("renames the campaign without sending the configuration that changed during reauthentication", async () => {
    const campaign = { ...campaignFixture, name: "Saved campaign", status: "CREATED", recording_ids: [recordingFixture.id] };
    const config = { ...defaultCampaignConfig, target: { base_url: "https://saved.test" } };
    const writes: unknown[] = [];
    const revoke = show("/campaigns/campaign-1/edit", "/campaigns/:id/edit", <CampaignEditPage />, (path, token, init) => {
        if (path.endsWith("/campaign-1/config")) return Response.json({ ...config, limits: { ...config.limits, max_tests: token === original ? 100 : 500 } });
        if (path.endsWith("/campaigns/validate")) return Response.json(config);
        if (path.endsWith("/campaign-1")) {
            if (init?.method === "POST") writes.push(JSON.parse(String(init.body)));
            return Response.json(campaign);
        }
        return Response.json(path.endsWith("/recordings") ? [recordingFixture] : []);
    });
    fireEvent.change(await screen.findByLabelText("Campaign name"), { target: { value: "Renamed" } });
    await revoke();
    await restore();
    fireEvent.click(await screen.findByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(writes).toEqual([{ name: "Renamed" }]));
});

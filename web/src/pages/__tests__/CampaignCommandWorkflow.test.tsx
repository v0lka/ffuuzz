import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Route, Routes } from "react-router-dom";
import { fireEvent, render, screen, waitFor, within } from "@/test/test-utils";
import CampaignDetailPage from "@/pages/CampaignDetailPage";
import { campaignFixture, statsFixture } from "@/test/api-fixtures";
import { campaignCommandFixture as operation, campaignCommandResponse } from "@/test/campaign-command-fixtures";
import { defaultCampaignConfig } from "@/utils/campaignConfig";
import type { CampaignStatus } from "@/types/api";

const fetcher = vi.fn();
const reply = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
let status: CampaignStatus;
let write: (url: string, init: RequestInit) => Promise<Response>;
let observe: () => Response;
const posts = () => fetcher.mock.calls.filter(([, init]) => init.method === "POST");
function show() {
    return render(<Routes><Route path="/campaigns/:id" element={<CampaignDetailPage />} /></Routes>, { initialEntries: ["/ui/campaigns/campaign-1"] });
}
beforeEach(() => {
    status = "CREATED";
    write = async () => campaignCommandResponse(operation);
    observe = () => reply({ ...operation, status: "COMPLETED" });
    fetcher.mockReset().mockImplementation(async (url: string, init: RequestInit) => {
        if (init.method === "POST") return write(url, init);
        if (url.startsWith("/api/v1/operations/")) return observe();
        if (url === "/api/v1/campaigns/campaign-1") return reply({ ...campaignFixture, status });
        if (url.endsWith("/config")) return reply(defaultCampaignConfig);
        if (url.endsWith("/stats")) return reply({ ...statsFixture, status });
        if (url.includes("/findings?") || url.includes("/analysis-jobs?")) return reply([]);
        throw new Error(`Unexpected request ${url}`);
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());

describe("campaign command interface", () => {
    // Pausing receipt acquisition is a local action, not a server-side Stop.
    it("pauses acceptance waiting and retries the same Start key without stopping execution", async () => {
        write = () => new Promise<Response>(() => {});
        show(); fireEvent.click(await screen.findByRole("button", { name: "Start" }));
        const pause = await screen.findByRole("button", { name: "Pause waiting for start receipt" });
        const key = new Headers(posts()[0]![1].headers).get("Idempotency-Key");
        fireEvent.click(pause);
        const retry = await screen.findByRole("button", { name: "Retry same start attempt" });
        expect(posts()).toHaveLength(1); expect(posts()[0]![1].signal.aborted).toBe(true);
        write = async () => campaignCommandResponse({ ...operation, status: "COMPLETED" });
        fireEvent.click(retry);
        await waitFor(() => expect(screen.getByRole("region", { name: "Start command" })).toHaveTextContent("Start command completed"));
        expect(posts()).toHaveLength(2); expect(posts().every(([url]) => url.endsWith("/start"))).toBe(true);
        expect(new Headers(posts()[1]![1].headers).get("Idempotency-Key")).toBe(key);
    });
    it("reads the actual terminal campaign after a fast successful start", async () => {
        write = async () => { status = "FINISHED"; return campaignCommandResponse({ ...operation, status: "COMPLETED" }); };
        show(); fireEvent.click(await screen.findByRole("button", { name: "Start" }));
        const card = await screen.findByRole("region", { name: "Start command" });
        expect(await within(card).findByRole("status")).toHaveTextContent("Start command completed");
        expect(await screen.findByText("FINISHED", { selector: ".badge" })).toBeInTheDocument();
        expect(screen.queryByText("RUNNING", { selector: ".badge" })).not.toBeInTheDocument(); expect(posts()).toHaveLength(1);
    });
    it("shows a FAILED receipt as a failure with a safe explanation", async () => {
        observe = () => reply({ ...operation, status: "FAILED", error_code: "INVALID_STATE", result: { password: "private" } });
        show(); fireEvent.click(await screen.findByRole("button", { name: "Start" }));
        const card = await screen.findByRole("region", { name: "Start command" });
        await waitFor(() => expect(within(card).getByRole("alert")).toHaveTextContent("Start command failed"));
        expect(card).toHaveTextContent("INVALID_STATE"); expect(card).not.toHaveTextContent("private"); expect(card).not.toHaveTextContent("Start command completed");
        expect(posts()).toHaveLength(1);
    });
    it("explains a durable unclassified-recording failure and offers review without repeating Start", async () => {
        observe = () => reply({ ...operation, status: "FAILED", error_code: "RECORDING_KIND_REQUIRED", result: { message: "private diagnostics" } });
        show(); fireEvent.click(await screen.findByRole("button", { name: "Start" }));
        const card = await screen.findByRole("region", { name: "Start command" });
        await waitFor(() => expect(within(card).getByRole("alert")).toHaveTextContent("Choose a replay purpose"));
        expect(within(card).getByRole("link", { name: "Review selected recordings" })).toHaveAttribute("href", "/ui/campaigns/campaign-1/edit");
        expect(card).not.toHaveTextContent("private diagnostics"); expect(card).not.toHaveTextContent("completed");
        expect(posts()).toHaveLength(1); expect(screen.getByRole("button", { name: "Start" })).toBeEnabled();
    });
    it("retains only the recording UUID from an immediate kind-required rejection", async () => {
        const recordingId = "55555555-5555-4555-8555-555555555555";
        write = async () => reply({ error: "RECORDING_KIND_REQUIRED", message: `choose independent or scenario for recording ${recordingId}`, request_id: "kind-required" }, 409);
        show(); fireEvent.click(await screen.findByRole("button", { name: "Start" }));
        const link = await screen.findByRole("link", { name: `Choose purpose for recording ${recordingId}` });
        expect(link).toHaveAttribute("href", `/ui/recordings/${recordingId}`);
        expect(posts()).toHaveLength(1);
        expect(screen.getByRole("region", { name: "Start command" })).not.toHaveTextContent("choose independent or scenario for recording");
    });
    it("offers the same ambiguous attempt and keeps Stop available", async () => {
        let fail = true;
        write = async () => { if (fail) throw new TypeError("private transport diagnostics"); return campaignCommandResponse({ ...operation, status: "COMPLETED" }); };
        show(); fireEvent.click(await screen.findByRole("button", { name: "Start" }));
        const retry = await screen.findByRole("button", { name: "Retry same start attempt" });
        expect(screen.getByRole("button", { name: "Start" })).toBeDisabled(); expect(screen.getByRole("button", { name: "Stop" })).toBeEnabled();
        const key = posts()[0]![1].headers["idempotency-key"];
        fail = false; fireEvent.click(retry);
        await waitFor(() => expect(screen.getByRole("region", { name: "Start command" })).toHaveTextContent("Start command completed"));
        expect(posts()).toHaveLength(2); expect(posts()[1]![1].headers["idempotency-key"]).toBe(key);
        expect(screen.queryByText(/private transport/)).not.toBeInTheDocument();
    });
    it("waits for the Start identity before stopping startup", async () => {
        let accept!: (response: Response) => void;
        write = async url => url.endsWith("/start") ? new Promise<Response>(resolve => { accept = resolve; }) : campaignCommandResponse({ ...operation, id: "stop-op", kind: "stop_campaign", status: "COMPLETED" });
        show(); fireEvent.click(await screen.findByRole("button", { name: "Start" }));
        fireEvent.click(await screen.findByRole("button", { name: "Stop" }));
        await waitFor(() => expect(screen.getByRole("region", { name: "Stop command" })).toHaveTextContent("Sending stop command"));
        expect(posts()).toHaveLength(1);
        accept(campaignCommandResponse(operation));
        await waitFor(() => expect(screen.getByRole("region", { name: "Stop command" })).toHaveTextContent("Stop command completed"));
        expect(posts().map(([url]) => url)).toEqual(["/api/v1/campaigns/campaign-1/start", "/api/v1/campaigns/campaign-1/stop?run_id=55555555-5555-4555-8555-555555555555"]);
    });
    it("resumes receipt reads after an error without resubmitting the command", async () => {
        observe = () => reply({ error: "UNAVAILABLE", message: "secret database diagnostics", request_id: "internal" }, 503);
        show(); fireEvent.click(await screen.findByRole("button", { name: "Start" }));
        const resume = await screen.findByRole("button", { name: "Resume start updates" });
        expect(screen.getByRole("region", { name: "Start command" })).toHaveTextContent("Start command accepted");
        expect(screen.getByRole("button", { name: "Stop" })).toBeEnabled();
        observe = () => reply({ ...operation, status: "COMPLETED" }); fireEvent.click(resume);
        await waitFor(() => expect(screen.getByRole("region", { name: "Start command" })).toHaveTextContent("Start command completed"));
        expect(posts()).toHaveLength(1); expect(screen.queryByText(/secret database/)).not.toBeInTheDocument();
    });
    it("restores a saved acceptance after reload using only GET", async () => {
        sessionStorage.setItem("ffuuzz.campaign-command.v1:campaign-1:start", JSON.stringify({ key: "original-key", receipt: operation }));
        show();
        await waitFor(() => expect(screen.getByRole("region", { name: "Start command" })).toHaveTextContent("Start command completed"));
        expect(posts()).toHaveLength(0); expect(fetcher.mock.calls.some(([url]) => url === "/api/v1/operations/operation-1")).toBe(true);
    });
});

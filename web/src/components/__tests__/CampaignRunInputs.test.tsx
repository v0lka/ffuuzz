import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, fireEvent, waitFor, within, act } from "@/test/test-utils";
import { CampaignRunInputs } from "../CampaignRunInputs";
import { CampaignRuns } from "../CampaignRuns";
import { campaignRunFixture } from "@/test/campaign-run-fixtures";
import { campaignCommandFixture, campaignCommandResponse } from "@/test/campaign-command-fixtures";
import type { CampaignRun } from "@/types/control-api.generated";

const fetcher = vi.fn();
const run: CampaignRun = { ...campaignRunFixture, id: "11111111-1111-4111-8111-111111111111", inputs_retained: true, inputs_expire_at: "2030-01-01T00:00:00Z" };
const receipt = { ...campaignCommandFixture, kind: "repeat_campaign_run", resource_id: run.campaign_id };
const reply = (value: unknown, status = 200) => new Response(status === 204 ? null : JSON.stringify(value), { status });
let current: CampaignRun;
const writes = () => fetcher.mock.calls.filter(([, init]) => init.method !== "GET");
beforeEach(() => {
    current = { ...run }; sessionStorage.clear();
    fetcher.mockReset().mockImplementation(async (url: string, init: RequestInit) => {
        if (init.method === "POST") return campaignCommandResponse(receipt);
        if (init.method === "DELETE") { current = { ...current, inputs_retained: false, inputs_expire_at: undefined }; return reply(undefined, 204); }
        if (url.includes("/operations/")) return reply({ ...receipt, status: "COMPLETED", result: { config: "PRIVATE_CONFIGURATION", inputs: "PRIVATE_COOKIE", llm_plan: "PRIVATE_PLAN" } });
        return reply(url.includes("/runs?") ? [current] : current);
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => { vi.unstubAllGlobals(); vi.useRealTimers(); });
function show(value = run) { return render(<CampaignRunInputs run={value} campaignStatus="FINISHED" />, { initialEntries: ["/ui"] }); }
function history() { return render(<CampaignRuns campaignId={run.campaign_id} status="FINISHED" />, { initialEntries: ["/ui"] }); }
function confirmRepeat() {
    fireEvent.click(screen.getByRole("button", { name: "Repeat saved run" }));
    const dialog = screen.getByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Repeat saved run" }));
}

// Integration covers real command persistence, receipt observation and history invalidation.
describe("saved HTTP run input actions", () => {
    it("cancels native repeat confirmation with Escape without sending traffic", () => {
        show();
        const trigger = screen.getByRole("button", { name: "Repeat saved run" }); trigger.focus();
        fireEvent.click(trigger);
        const dialog = screen.getByRole("dialog", { name: "Repeat saved run" });
        expect(dialog).toHaveAttribute("open"); expect(within(dialog).getByRole("button", { name: "Cancel" })).toHaveFocus();
        fireEvent(dialog, new Event("cancel", { cancelable: true }));
        expect(screen.queryByRole("dialog")).not.toBeInTheDocument(); expect(trigger).toHaveFocus(); expect(writes()).toHaveLength(0);
    });
    it("uses one confirmation, follows a repeat receipt and refreshes history without exposing inputs", async () => {
        let accepted = false;
        const nextRun = { ...run, id: "44444444-4444-4444-8444-444444444444", source_run_id: run.id };
        fetcher.mockImplementation(async (url: string, init: RequestInit) => {
            if (init.method === "POST") { accepted = true; return campaignCommandResponse(receipt); }
            if (url.includes("/operations/")) return reply({ ...receipt, status: "COMPLETED", result: { config: "PRIVATE_CONFIGURATION", inputs: "PRIVATE_COOKIE", llm_plan: "PRIVATE_PLAN" } });
            return reply(url.includes("/runs?") ? accepted ? [nextRun, run] : [run] : url.endsWith(nextRun.id) ? nextRun : run);
        });
        history(); await screen.findByText(run.seed);
        fireEvent.click(screen.getByRole("button", { name: "Repeat saved run" }));
        let dialog = screen.getByRole("dialog");
        expect(within(dialog).getByRole("button", { name: "Repeat saved run" })).toBeEnabled();
        expect(within(dialog).queryByRole("checkbox")).not.toBeInTheDocument();
        expect(dialog).toHaveTextContent("original target with the saved cookies and tokens");
        expect(dialog).toHaveTextContent("Current campaign settings are not used");
        fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" })); expect(writes()).toHaveLength(0);
        fireEvent.click(screen.getByRole("button", { name: "Repeat saved run" })); dialog = screen.getByRole("dialog");
        fireEvent.click(within(dialog).getByRole("button", { name: "Repeat saved run" }));
        await screen.findByText(/Repeat command completed/);
        expect(writes()).toHaveLength(1); expect(writes()[0]![0]).toBe(`/api/v1/campaigns/${run.campaign_id}/runs/${run.id}/repeat`);
        expect(writes()[0]![1].body).toBeUndefined();
        await waitFor(() => expect(fetcher.mock.calls.filter(([url]) => String(url).includes("/runs?")).length).toBeGreaterThan(1));
        expect(screen.getByRole("button", { name: `View run ${run.id}` })).toHaveAttribute("aria-pressed", "true");
        expect(await screen.findByRole("button", { name: `View run ${nextRun.id}` })).toHaveAttribute("aria-pressed", "false");
        expect(fetcher.mock.calls.some(([url]) => String(url).endsWith(`/runs/${nextRun.id}`))).toBe(false);
        expect(fetcher.mock.calls.some(([url]) => String(url).includes(`/operations/${receipt.id}`))).toBe(true);
        expect(document.body).not.toHaveTextContent(/PRIVATE_CONFIGURATION|PRIVATE_COOKIE|PRIVATE_PLAN/);
        expect(JSON.stringify(Object.values(sessionStorage))).not.toContain("PRIVATE_");
        expect(screen.getByText(/Mutation planning does not call the LLM again/)).toBeInTheDocument();
        expect(screen.getByText(/Results may differ/)).toBeInTheDocument();
    });
    it("restores an ambiguous repeat after remount and reuses its exact key without an automatic POST", async () => {
        let first = true;
        fetcher.mockImplementation(async (_url: string, init: RequestInit) => {
            if (init.method === "POST") { if (first) { first = false; throw new TypeError("PRIVATE_CONNECTION"); } return campaignCommandResponse({ ...receipt, status: "COMPLETED" }); }
            return reply(current);
        });
        const view = show(); confirmRepeat(); await screen.findByText(/Acceptance is unknown/);
        expect(writes()).toHaveLength(1); view.unmount();
        show(); expect(writes()).toHaveLength(1);
        fireEvent.click(screen.getByRole("button", { name: "Retry same repeat attempt" })); await screen.findByText(/Repeat command completed/);
        expect(writes()).toHaveLength(2);
        expect(writes()[0]![1].headers["idempotency-key"]).toBe(writes()[1]![1].headers["idempotency-key"]);
        expect(document.body).not.toHaveTextContent("PRIVATE_CONNECTION");
    });
    it("keeps attempts for different source runs independent", async () => {
        fetcher.mockImplementation(async (_url: string, init: RequestInit) => { if (init.method === "POST") throw new Error("Dropped"); return reply(current); });
        const view = show(); confirmRepeat(); await screen.findByText(/Acceptance is unknown/); view.unmount();
        const other = { ...run, id: "22222222-2222-4222-8222-222222222222" }; show(other);
        expect(screen.queryByRole("button", { name: "Retry same repeat attempt" })).not.toBeInTheDocument();
        confirmRepeat(); await screen.findByText(/Acceptance is unknown/);
        expect(writes()).toHaveLength(2); expect(writes()[1]![0]).toContain(`/runs/${other.id}/repeat`);
        expect(writes()[0]![1].headers["idempotency-key"]).not.toBe(writes()[1]![1].headers["idempotency-key"]);
    });
    it.each([
        { ...run, inputs_retained: false, inputs_expire_at: undefined },
        { ...run, inputs_retained: false, inputs_expire_at: "2020-01-01T00:00:00Z" },
        { ...run, inputs_expire_at: "2020-01-01T00:00:00Z" },
    ])("disables repeats for absent or expired snapshots %#", value => {
        show(value); expect(screen.getByRole("button", { name: "Repeat saved run" })).toBeDisabled(); expect(writes()).toHaveLength(0);
    });
    it("disables a repeat when its snapshot expires while the confirmation is open", async () => {
        vi.useFakeTimers(); vi.setSystemTime(new Date("2026-10-19T12:00:00Z"));
        const view = show({ ...run, inputs_expire_at: "2026-10-19T12:01:00Z" });
        fireEvent.click(screen.getByRole("button", { name: "Repeat saved run" }));
        const dialog = screen.getByRole("dialog");
        expect(within(dialog).getByRole("button", { name: "Repeat saved run" })).toBeEnabled();
        await act(async () => { await vi.advanceTimersByTimeAsync(61_000); });
        expect(within(dialog).getByRole("button", { name: "Repeat saved run" })).toBeDisabled();
        expect(screen.getByText("Saved inputs expired")).toBeInTheDocument(); expect(writes()).toHaveLength(0); view.unmount();
    });
    it("blocks a repeat during an active campaign but still offers snapshot deletion", () => {
        render(<CampaignRunInputs run={run} campaignStatus="RUNNING" />, { initialEntries: ["/ui"] });
        expect(screen.getByRole("button", { name: "Repeat saved run" })).toBeDisabled();
        expect(screen.getByRole("button", { name: "Delete saved inputs" })).toBeEnabled();
        fireEvent.click(screen.getByRole("button", { name: "Delete saved inputs" }));
        expect(screen.getByRole("dialog", { hidden: true })).toHaveTextContent("An already running campaign continues");
    });
    it("deletes only the sensitive snapshot and retains the selected history and counters", async () => {
        history(); await screen.findByText(run.seed);
        fireEvent.click(screen.getByRole("button", { name: "Delete saved inputs" }));
        fireEvent.click(within(screen.getByRole("dialog", { hidden: true })).getByRole("button", { name: "Delete input snapshot", hidden: true }));
        await screen.findByText("Saved inputs deleted. The run history remains available.");
        await waitFor(() => expect(screen.getByRole("button", { name: "Repeat saved run" })).toBeDisabled());
        expect(screen.getByText(run.seed)).toBeInTheDocument(); expect(screen.getByRole("button", { name: `View run ${run.id}` })).toBeInTheDocument();
        expect(writes()).toHaveLength(1); expect(writes()[0]![0]).toBe(`/api/v1/campaigns/${run.campaign_id}/runs/${run.id}/inputs`); expect(writes()[0]![1].method).toBe("DELETE");
        expect(within(screen.getByRole("region", { name: "Selected campaign run" })).getByText("5")).toBeInTheDocument();
    });
    it.each([
        ["RUN_INPUTS_UNAVAILABLE", 409, "saved inputs are unavailable"], ["INCOMPATIBLE_RUN", 409, "incompatible"],
        ["ALREADY_RUNNING", 409, "already starting or running"], ["INVALID_CONFIG", 422, "saved configuration cannot be used"],
    ])("keeps %s a safe command error without repeating it", async (error, status, message) => {
        fetcher.mockImplementation(async () => reply({ error, message: "PRIVATE_TOKEN https://private.test", request_id: "repeat-request" }, status as number));
        show(); confirmRepeat(); await screen.findByRole("alert");
        expect(screen.getByRole("region", { name: "Repeat command" })).toHaveTextContent(message);
        expect(document.body).not.toHaveTextContent(/PRIVATE_TOKEN|private\.test/); expect(writes()).toHaveLength(1);
        expect(screen.getByRole("button", { name: "Delete saved inputs" })).toBeEnabled();
    });
    it("keeps snapshot availability after a failed deletion without automatic retries", async () => {
        fetcher.mockImplementation(async () => reply({ error: "UNAVAILABLE", message: "PRIVATE_COOKIE", request_id: "delete-request" }, 503));
        show(); fireEvent.click(screen.getByRole("button", { name: "Delete saved inputs" }));
        fireEvent.click(within(screen.getByRole("dialog", { hidden: true })).getByRole("button", { name: "Delete input snapshot", hidden: true }));
        await screen.findByRole("alert"); expect(screen.getByText("Saved inputs available")).toBeInTheDocument();
        expect(screen.getByRole("button", { name: "Repeat saved run" })).toBeEnabled();
        expect(writes()).toHaveLength(1); expect(document.body).not.toHaveTextContent("PRIVATE_COOKIE");
    });
    it.each(["RUN_INPUTS_UNAVAILABLE", "INCOMPATIBLE_RUN"])("shows a terminal %s operation without treating acceptance as success", async error_code => {
        fetcher.mockImplementation(async (_url: string, init: RequestInit) => init.method === "POST" ? campaignCommandResponse(receipt) : reply({ ...receipt, status: "FAILED", error_code }));
        show(); confirmRepeat(); await screen.findByRole("alert");
        expect(screen.getByRole("region", { name: "Repeat command" })).toHaveTextContent(`Repeat command failed`);
        expect(screen.getByRole("region", { name: "Repeat command" })).toHaveTextContent(error_code);
        expect(screen.queryByText(/Repeat command completed/)).not.toBeInTheDocument();
        expect(screen.getByRole("button", { name: "Delete saved inputs" })).toBeEnabled(); expect(writes()).toHaveLength(1);
        if (error_code === "RUN_INPUTS_UNAVAILABLE") expect(screen.getByRole("button", { name: "Repeat saved run" })).toBeDisabled();
    });
    it("resumes only observation after an accepted repeat receipt cannot be refreshed", async () => {
        let failed = true;
        fetcher.mockImplementation(async (_url: string, init: RequestInit) => init.method === "POST" ? campaignCommandResponse(receipt) : failed ? reply({ error: "UNAVAILABLE", message: "PRIVATE_DIAGNOSTIC", request_id: "observe" }, 503) : reply({ ...receipt, status: "COMPLETED" }));
        show(); confirmRepeat(); await screen.findByText(/Receipt updates could not be read/);
        expect(screen.getByRole("button", { name: "Repeat saved run" })).toBeDisabled(); expect(writes()).toHaveLength(1);
        failed = false; fireEvent.click(screen.getByRole("button", { name: "Resume repeat updates" })); await screen.findByText(/Repeat command completed/);
        expect(writes()).toHaveLength(1); expect(document.body).not.toHaveTextContent("PRIVATE_DIAGNOSTIC");
    });
    it("opens the source run using history reads without repeating it", async () => {
        const source = "33333333-3333-4333-8333-333333333333";
        current = { ...run, source_run_id: source };
        fetcher.mockImplementation(async (url: string) => reply(url.includes("/runs?") ? [current] : url.endsWith(`/runs/${source}`) ? { ...run, id: source } : current));
        history(); fireEvent.click(await screen.findByRole("button", { name: source }));
        await waitFor(() => expect(fetcher.mock.calls.some(([url]) => String(url).endsWith(`/runs/${source}`))).toBe(true));
        expect(writes()).toHaveLength(0);
    });
});

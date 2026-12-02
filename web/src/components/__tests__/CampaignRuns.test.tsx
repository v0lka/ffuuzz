import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, fireEvent, waitFor, within } from "@/test/test-utils";
import { CampaignRuns } from "@/components/CampaignRuns";
import { campaignRunFixture as run } from "@/test/campaign-run-fixtures";

const fetcher = vi.fn();
const reply = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
beforeEach(() => { fetcher.mockReset().mockImplementation(async (url: string) => reply(url.includes("?limit=") ? [run] : run)); vi.stubGlobal("fetch", fetcher); });
afterEach(() => vi.unstubAllGlobals());
const show = (query = "") => render(<CampaignRuns campaignId={run.campaign_id} status="FINISHED" activeRunId={run.id} />, { initialEntries: [`/ui/campaigns/${run.campaign_id}${query}`] });

// History is read-only and shows per-run counters without exposing saved configuration.
describe("campaign run history", () => {
    it("shows exact seed, times, both finding counts and execution for the selected run", async () => {
        show(); expect(await screen.findByText(run.seed)).toBeInTheDocument();
        const detail = screen.getByRole("region", { name: "Selected campaign run" });
        for (const text of ["Tests completed", "New findings", "Unique findings observed", "Requests sent", "Request errors", "Started", "Finished"]) expect(within(detail).getByText(text)).toBeInTheDocument();
        expect(within(detail).getByText("5")).toBeInTheDocument(); expect(within(detail).getByText("2")).toBeInTheDocument(); expect(within(detail).getByText("3")).toBeInTheDocument();
        expect(screen.getByText("Latest main run")).toBeInTheDocument();
        expect(screen.getByText(/exclude manual reproduction/)).toBeInTheDocument();
        expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
    it("paginates and selects a specific run without starting or retrying work", async () => {
        fetcher.mockImplementation(async (url: string) => {
            if (url.includes("?limit=")) return reply(url.includes("offset=20") ? [{ ...run, id: "run-older", seed: "42" }] : Array.from({ length: 20 }, (_, index) => ({ ...run, id: `run-${index}` })));
            return reply({ ...run, id: url.split("/").pop(), seed: url.endsWith("run-older") ? "42" : run.seed });
        });
        show(); await screen.findByRole("button", { name: "View run run-0" });
        fireEvent.click(screen.getByRole("button", { name: "Next" }));
        fireEvent.click(await screen.findByRole("button", { name: "View run run-older" }));
        expect(await screen.findByText("42")).toBeInTheDocument();
        expect(screen.getByRole("button", { name: "Previous" })).toBeEnabled(); expect(screen.getByRole("button", { name: "Next" })).toBeDisabled();
        expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
    it("reads deep-linked identity and keeps a foreign 404 visible without falling back", async () => {
        fetcher.mockImplementation(async (url: string) => url.endsWith("/foreign") ? reply({ error: "NOT_FOUND", message: "Run not found", request_id: "run-404" }, 404) : reply([run]));
        show("?campaign_run=foreign");
        expect(await screen.findByRole("alert")).toHaveTextContent("run-404");
        expect(screen.queryByText(run.seed)).not.toBeInTheDocument();
        expect(fetcher.mock.calls.some(([url]) => String(url).endsWith(`/runs/${run.id}`))).toBe(false);
    });
    it("shows a 200 empty page without inventing a run", async () => {
        fetcher.mockImplementation(async () => reply([])); show();
        await screen.findByText("No campaign runs on this page.");
        expect(screen.queryByRole("region", { name: "Selected campaign run" })).not.toBeInTheDocument();
        expect(fetcher).toHaveBeenCalledTimes(1);
    });
    it("preserves legitimate zero counts, unavailable execution and unrecorded inputs", async () => {
        const value = { ...run, tests_done: 0, findings_total: 0, observed_findings: 0, recording_ids: null, execution: { ...run.execution, available: false } };
        fetcher.mockImplementation(async (url: string) => reply(url.includes("?limit=") ? [value] : value)); show();
        await screen.findByText(run.seed); const detail = screen.getByRole("region", { name: "Selected campaign run" });
        expect(within(detail).getAllByText("0")).toHaveLength(3);
        expect(within(detail).getByText("Not recorded")).toBeInTheDocument(); expect(within(detail).getByText(/Execution measurements are unavailable/)).toBeInTheDocument();
        expect(within(detail).queryByText("11")).not.toBeInTheDocument();
    });
    it("does not show a private configuration or injected execution fields", async () => {
        const value = { ...run, config: { api_key: "PRIVATE_CONFIG" }, execution: { ...run.execution, private_config: "PRIVATE_EXECUTION" } };
        fetcher.mockImplementation(async (url: string) => reply(url.includes("?limit=") ? [value] : value)); show();
        await screen.findByText(run.seed); expect(document.body).not.toHaveTextContent(/PRIVATE_CONFIG|PRIVATE_EXECUTION/);
    });
    it("keeps a failed history read distinct from an empty result", async () => {
        fetcher.mockImplementation(async () => reply({ error: "UNAVAILABLE", message: "History unavailable", request_id: "run-history" }, 503)); show();
        await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent("run-history"));
        expect(screen.queryByText("No campaign runs on this page.")).not.toBeInTheDocument();
    });
    it.each([
        ["TEST_LIMIT", "Test limit reached"], ["REQUEST_LIMIT", "Request limit reached"], ["DURATION_LIMIT", "Duration limit reached"],
        ["USER_STOPPED", "Stopped by user"], ["RUNTIME_SHUTDOWN", "Server shut down"], ["STORAGE_LIMIT", "Storage limit reached"],
        ["PROCESS_INTERRUPTED", "Process interrupted"], ["CANCELED", "Canceled"], ["PRIVATE_DIAGNOSTIC", "Other completion reason"],
    ])("labels the HTTP completion reason %s safely", async (completion_reason, label) => {
        const value = { ...run, completion_reason };
        fetcher.mockImplementation(async (url: string) => reply(url.includes("?limit=") ? [value] : value)); show();
        await screen.findByText(run.seed);
        const detail = screen.getByRole("region", { name: "Selected campaign run" });
        expect(within(detail).getByText(label)).toBeInTheDocument();
        expect(document.body).not.toHaveTextContent("PRIVATE_DIAGNOSTIC");
    });
});

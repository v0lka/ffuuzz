import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@/test/test-utils";
import { FindingOccurrences } from "@/components/FindingOccurrences";
import { listFindingOccurrences } from "@/api/findingOccurrences";

const row = { run_id: "run-1", campaign_id: "campaign-1", finding_id: "finding-1", first_seen_at: "2026-10-19T10:00:00Z" };
const fetcher = vi.fn(), reply = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
beforeEach(() => { fetcher.mockReset().mockImplementation(async () => reply([row])); vi.stubGlobal("fetch", fetcher); });
afterEach(() => vi.unstubAllGlobals());
const show = () => render(<FindingOccurrences findingId={row.finding_id} campaignId={row.campaign_id} />, { initialEntries: ["/ui/findings/finding-1"] });

describe("finding run observations", () => {
    it("loads only on opening and links to an exact run without changing the finding", async () => {
        show(); expect(fetcher).not.toHaveBeenCalled();
        fireEvent.click(screen.getByRole("button", { name: /Show runs/ }));
        expect(await screen.findByRole("link", { name: "run-1" })).toHaveAttribute("href", "/ui/campaigns/campaign-1?campaign_run=run-1");
        expect(screen.getByText(/do not represent a new triage confirmation/)).toBeInTheDocument();
        expect(fetcher.mock.calls[0]![0]).toBe("/api/v1/findings/finding-1/occurrences?limit=20&offset=0");
        expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
    it("paginates observations and preserves empty legacy history", async () => {
        fetcher.mockImplementation(async (url: string) => reply(url.includes("offset=20") ? [] : Array.from({ length: 20 }, (_, index) => ({ ...row, run_id: `run-${index}` }))));
        show(); fireEvent.click(screen.getByRole("button", { name: /Show runs/ })); await screen.findByRole("link", { name: "run-0" });
        fireEvent.click(screen.getByRole("button", { name: "Next" })); await screen.findByText(/Older findings may have no run history/);
        expect(screen.getByRole("button", { name: "Previous" })).toBeEnabled(); expect(screen.getByRole("button", { name: "Next" })).toBeDisabled();
    });
    it("cancels a pending observation read when the panel closes", async () => {
        let signal: AbortSignal | undefined;
        fetcher.mockImplementation((_url: string, init: RequestInit) => new Promise((_resolve, reject) => {
            signal = init.signal as AbortSignal;
            signal.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")), { once: true });
        }));
        show(); fireEvent.click(screen.getByRole("button", { name: /Show runs/ })); await waitFor(() => expect(signal).toBeDefined());
        fireEvent.click(screen.getByRole("button", { name: /Hide runs/ })); expect(signal?.aborted).toBe(true);
        expect(screen.queryByText("Loading run observations…")).not.toBeInTheDocument();
    });
    it("keeps read errors distinct from a missing history", async () => {
        fetcher.mockImplementation(async () => reply({ error: "UNAVAILABLE", message: "History unavailable", request_id: "occurrences-503" }, 503));
        show(); fireEvent.click(screen.getByRole("button", { name: /Show runs/ }));
        expect(await screen.findByRole("alert")).toHaveTextContent("occurrences-503");
        expect(screen.queryByText(/Older findings may have no run history/)).not.toBeInTheDocument();
    });
    it.each([
        [{ ...row, finding_id: "foreign" }], [{ ...row, campaign_id: "foreign" }], [{ ...row, first_seen_at: "broken" }],
        [row, row], Array.from({ length: 21 }, (_, index) => ({ ...row, run_id: `run-${index}` })),
    ])("rejects foreign, malformed or unbounded observation pages %#", async rows => {
        fetcher.mockImplementation(async () => reply(rows)); await expect(listFindingOccurrences(row.finding_id, row.campaign_id)).rejects.toThrow();
    });
    it("projects only public fields and forwards cancellation", async () => {
        const controller = new AbortController(); fetcher.mockImplementation(async () => reply([{ ...row, raw_error: "PRIVATE_DIAGNOSTIC" }]));
        expect(await listFindingOccurrences(row.finding_id, row.campaign_id, 0, controller.signal)).toEqual([row]);
        expect(fetcher.mock.calls[0]![1].signal).toBe(controller.signal);
    });
});

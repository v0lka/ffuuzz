import { beforeEach, afterEach, describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent, within } from "@/test/test-utils";
import { FindingsTimeline } from "@/components/FindingsTimeline";
const fetcher = vi.fn();
let fail = false, empty = false;
beforeEach(() => {
    fail = false; empty = false;
    fetcher.mockReset().mockImplementation(async (url: string) => {
        if (fail) return { ok: false, status: 503, json: async () => ({ error: "TIMELINE_UNAVAILABLE", message: "temporarily unavailable", request_id: "timeline-request" }) };
        const next = url.includes("offset=50");
        const items = empty ? [] : Array.from({ length: next ? 1 : 50 }, (_, index) => ({ id: `${next ? "second" : "first"}-${index}`, created_at: "2026-10-16T10:00:00Z", type: "SERVER_ERROR", status: "CONFIRMED", severity: "HIGH", method: "POST", endpoint: next ? "/second-page" : "/first-page", mutation_type: "schema_boundary" }));
        return { ok: true, status: 200, json: async () => ({ campaign_id: "c1", items, limit: 50, offset: next ? 50 : 0 }) };
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());
const show = () => render(<FindingsTimeline campaignId="c1" />, { initialEntries: ["/ui/campaigns/c1"] });
describe("Finding timeline", () => {
    it("shows mutation and endpoint metadata, paginates, and links to the finding", async () => {
        show(); const list = await screen.findByRole("list", { name: "Finding events" });
        expect(within(list).getAllByText("Mutation: schema_boundary")).toHaveLength(50);
        expect(within(list).getAllByRole("link")[0]).toHaveAttribute("href", "/ui/findings/first-0");
        fireEvent.click(screen.getByRole("button", { name: "Next" }));
        await screen.findByText("POST /second-page");
        expect(screen.queryByText("POST /first-page")).not.toBeInTheDocument();
        expect(screen.getByRole("button", { name: "Next" })).toBeDisabled();
        expect(fetcher.mock.calls.every(([url]) => String(url).includes("/timeline?"))).toBe(true);
    });
    it("shows an explicit empty page", async () => {
        empty = true; show();
        await screen.findByText("No findings on this timeline page.");
        expect(screen.getByRole("button", { name: "Previous" })).toBeDisabled();
    });
    it("retains the server request ID and supports retry", async () => {
        fail = true; show(); expect(await screen.findByRole("alert")).toHaveTextContent("timeline-request");
        fail = false; fireEvent.click(screen.getByRole("button", { name: "Retry timeline" }));
        await screen.findByRole("list", { name: "Finding events" });
    });
});

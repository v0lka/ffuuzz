import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@/test/test-utils";
import CampaignsPage from "../CampaignsPage";
import FindingsPage from "../FindingsPage";
import RecordingsPage from "../RecordingsPage";
import { campaignFixture, recordingFixture } from "@/test/api-fixtures";
import { findingFixture } from "@/test/finding-fixtures";
import { emptyCaptureFixture } from "@/test/capture-fixtures";

const cases = [
    { kind: "campaigns", Page: CampaignsPage, empty: "No campaigns yet", filteredEmpty: "No matching campaigns" },
    { kind: "findings", Page: FindingsPage, empty: "No findings", filteredEmpty: "No matching findings" },
    { kind: "recordings", Page: RecordingsPage, empty: "No recordings yet", filteredEmpty: "No recordings yet" },
] as const;
type Kind = typeof cases[number]["kind"];
const origin = { origin: "https://example.test:443", scheme: "https", host: "example.test", port: 443, recording_count: 20, paths: [{ segment: "api", full_path: "/api", recording_count: 20, children: [] }] };
const rows = {
    campaigns: Array.from({ length: 20 }, (_, index) => ({ ...campaignFixture, id: `campaign-${index}`, name: `Campaign ${index}`, status: "CREATED" })),
    findings: Array.from({ length: 20 }, (_, index) => ({ ...findingFixture, id: `finding-${index}`, endpoint: `/api/item-${index}` })),
    recordings: Array.from({ length: 20 }, (_, index) => ({ ...recordingFixture, id: `recording-${index}`, target: { ...recordingFixture.target, path: `/api/item-${index}` } })),
};
const fetcher = vi.fn();
const reply = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
let later: (signal?: AbortSignal) => Response | Promise<Response>;
let initialEmpty: boolean;
const reads = (kind: Kind) => fetcher.mock.calls.filter(([raw]) => {
    const url = new URL(raw, "https://local.test");
    return url.pathname === `/api/v1/${kind}` && url.searchParams.get("limit") === "20";
});
const lastParams = (kind: Kind) => Object.fromEntries(new URL(String(reads(kind).slice(-1)[0]![0]), "https://local.test").searchParams);
const expectedFilters = {
    campaigns: { status: "CREATED" },
    findings: { campaign_id: campaignFixture.id, type: "SERVER_ERROR", status: "UNCONFIRMED" },
    recordings: { scheme: "https", host: "example.test", port: "443", path_prefix: "/api" },
};

beforeEach(() => {
    initialEmpty = false; later = () => reply([]);
    localStorage.setItem("ffuuzz:tree-expanded", JSON.stringify([origin.origin]));
    fetcher.mockReset().mockImplementation(async (raw: string, init: RequestInit) => {
        const url = new URL(raw, "https://local.test");
        if (init.method !== "GET") throw new Error(`Unexpected write ${raw}`);
        if (url.pathname.endsWith("/capture-status")) return reply(emptyCaptureFixture);
        if (url.pathname === "/api/v1/recordings/tree/page") return reply({ items: [origin], counts_scope: "page" });
        if (url.pathname === "/api/v1/campaigns" && url.searchParams.get("limit") === "50") return reply([{ ...campaignFixture, name: "Selected campaign" }]);
        const kind = url.pathname.slice("/api/v1/".length) as Kind;
        if (!Object.prototype.hasOwnProperty.call(rows, kind)) throw new Error(`Unexpected read ${raw}`);
        if (Number(url.searchParams.get("offset")) > 0) return later(init.signal as AbortSignal | undefined);
        return reply(initialEmpty ? [] : rows[kind]);
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());

async function filter(kind: Kind) {
    await screen.findByRole("table");
    if (kind === "campaigns") fireEvent.change(screen.getByLabelText("Filter campaigns by status"), { target: { value: "CREATED" } });
    if (kind === "findings") {
        await screen.findByRole("option", { name: "Selected campaign" });
        fireEvent.change(screen.getByLabelText("Filter findings by campaign"), { target: { value: campaignFixture.id } });
        fireEvent.change(screen.getByLabelText("Filter findings by type"), { target: { value: "SERVER_ERROR" } });
        fireEvent.change(screen.getByLabelText("Filter findings by status"), { target: { value: "UNCONFIRMED" } });
    }
    if (kind === "recordings") {
        fireEvent.change(screen.getByPlaceholderText("Filter by..."), { target: { value: "example.test" } });
        fireEvent.click(await screen.findByText("api", { selector: "button" }));
    }
    await waitFor(() => expect(lastParams(kind)).toEqual({ ...expectedFilters[kind], limit: "20", offset: "0" }));
    await screen.findByRole("table");
}
function expectFilters(kind: Kind) {
    if (kind === "campaigns") expect(screen.getByLabelText("Filter campaigns by status")).toHaveValue("CREATED");
    if (kind === "findings") {
        expect(screen.getByLabelText("Filter findings by campaign")).toHaveValue(campaignFixture.id);
        expect(screen.getByLabelText("Filter findings by type")).toHaveValue("SERVER_ERROR");
        expect(screen.getByLabelText("Filter findings by status")).toHaveValue("UNCONFIRMED");
    }
    if (kind === "recordings") {
        expect(screen.getByPlaceholderText("Filter by...")).toHaveValue("example.test");
        expect(screen.getByRole("button", { name: "Clear endpoint filter" })).toBeInTheDocument();
    }
}

// Actual pages, hooks, API decoders and pagination share the same empty-page contract.
describe("list page pagination", () => {
    it.each(cases.flatMap(value => [200, 204].map(status => ({ ...value, status }))))("$kind returns from an empty HTTP $status page with all filters intact", async ({ kind, Page, filteredEmpty, status }) => {
        later = () => status === 204 ? new Response(null, { status }) : reply([]);
        render(<Page />, { initialEntries: [`/ui/${kind}`] }); await filter(kind);
        expect(screen.getByRole("button", { name: "Previous" })).toBeDisabled();
        fireEvent.click(screen.getByRole("button", { name: "Next" }));
        await screen.findByRole("heading", { name: filteredEmpty });
        expect(lastParams(kind)).toEqual({ ...expectedFilters[kind], limit: "20", offset: "20" });
        expect(screen.getByRole("button", { name: "Previous" })).toBeEnabled();
        expect(screen.getByRole("button", { name: "Next" })).toBeDisabled(); expectFilters(kind);
        fireEvent.click(screen.getByRole("button", { name: "Previous" }));
        const table = await screen.findByRole("table");
        expect(within(table).getAllByRole("row")).toHaveLength(21);
        expect(lastParams(kind)).toEqual({ ...expectedFilters[kind], limit: "20", offset: "0" });
        expectFilters(kind); expect(screen.getByRole("button", { name: "Previous" })).toBeDisabled();
        expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
    it.each(cases)("$kind keeps first-page empty results free of unusable pagination", async ({ kind, Page, empty }) => {
        initialEmpty = true; render(<Page />, { initialEntries: [`/ui/${kind}`] });
        await screen.findByRole("heading", { name: empty });
        expect(screen.queryByRole("button", { name: "Previous" })).not.toBeInTheDocument();
        expect(screen.queryByRole("button", { name: "Next" })).not.toBeInTheDocument();
    });
    it.each(cases)("$kind retains filters and backwards navigation during loading and after a page error", async ({ kind, Page, empty }) => {
        let finish!: (response: Response) => void;
        later = () => new Promise(resolve => { finish = resolve; });
        render(<Page />, { initialEntries: [`/ui/${kind}`] }); await filter(kind);
        fireEvent.click(screen.getByRole("button", { name: "Next" }));
        expect(document.querySelector(".loading-spinner")).toBeInTheDocument();
        expect(screen.getByRole("button", { name: "Previous" })).toBeEnabled();
        expect(screen.getByRole("button", { name: "Next" })).toBeDisabled(); expectFilters(kind);
        await act(async () => finish(reply({ error: "PAGE_FAILED", message: "Later page unavailable", request_id: "later-page" }, 503)));
        expect(await screen.findByRole("alert")).toHaveTextContent("Later page unavailable");
        expect(screen.queryByRole("heading", { name: empty })).not.toBeInTheDocument();
        expect(screen.getByRole("button", { name: "Previous" })).toBeEnabled(); expectFilters(kind);
        fireEvent.click(screen.getByRole("button", { name: "Previous" }));
        await screen.findByRole("table"); expectFilters(kind);
        expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    });
    it.each(cases)("$kind can leave a pending page without allowing its late response to replace the previous page", async ({ kind, Page }) => {
        let finish!: (response: Response) => void, signal: AbortSignal | undefined;
        later = current => { signal = current; return new Promise(resolve => { finish = resolve; }); };
        render(<Page />, { initialEntries: [`/ui/${kind}`] }); await filter(kind);
        fireEvent.click(screen.getByRole("button", { name: "Next" }));
        await waitFor(() => expect(signal).toBeDefined());
        fireEvent.click(screen.getByRole("button", { name: "Previous" }));
        await screen.findByRole("table"); expect(signal?.aborted).toBe(true);
        await act(async () => finish(reply([])));
        expect(within(screen.getByRole("table")).getAllByRole("row")).toHaveLength(21);
        expect(screen.getByRole("button", { name: "Page 1" })).toBeInTheDocument(); expectFilters(kind);
    });
});

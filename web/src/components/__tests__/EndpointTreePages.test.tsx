import { beforeEach, afterEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@/test/test-utils";
import { EndpointTree } from "../EndpointTree";
import { recordingTreePages, treeOriginFixture } from "@/test/recording-tree-fixtures";
import { campaignFixture } from "@/test/api-fixtures";
import { creationFixture, createdCampaignId } from "@/test/campaign-creation-fixtures";
import { campaignCommandResponse } from "@/test/campaign-command-fixtures";

const fetcher = vi.fn();
const reply = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
let nextFailure: boolean;
let initialFailure: boolean;
const pageReads = () => fetcher.mock.calls.filter(([url]) => String(url).startsWith("/api/v1/recordings/tree/page?"));
const writes = () => fetcher.mock.calls.filter(([, init]) => init.method !== "GET");
beforeEach(() => {
    nextFailure = false; initialFailure = false;
    localStorage.setItem("ffuuzz:tree-expanded", JSON.stringify([treeOriginFixture.origin, treeOriginFixture.origin + "/api"]));
    fetcher.mockReset().mockImplementation(async (url: string, init: RequestInit) => {
        if (url.startsWith("/api/v1/recordings/tree/page?")) {
            const offset = Number(new URL(url, "https://local.test").searchParams.get("offset"));
            if ((offset === 0 && initialFailure) || (offset === 50 && nextFailure)) return reply({ error: "READ_FAILED", message: "Unavailable", request_id: "tree-read" }, 503);
            return reply(recordingTreePages[offset / 50]);
        }
        if ((url === "/api/v1/campaigns" || url.startsWith("/api/v1/campaigns?")) && init.method === "GET") return reply([{ ...campaignFixture, status: "CREATED" }]);
        if (url === "/api/v1/campaigns/quick") return campaignCommandResponse({ ...creationFixture, kind: "quick_create_campaign" });
        if (url === `/api/v1/campaigns/${createdCampaignId}`) return reply({ ...campaignFixture, id: createdCampaignId, status: "CREATED" });
        if (url === "/api/v1/campaigns/campaign-1/recordings") return reply({ added: 999 });
        if (url.startsWith("/api/v1/recordings/by-prefix?") && init.method === "DELETE") return reply({ deleted: 999 });
        throw new Error(`Unexpected request: ${url}`);
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());
function show() { return render(<EndpointTree onFilterChange={vi.fn()} activeFilter={null} />, { initialEntries: ["/ui"] }); }
const openPrefixMenu = () => fireEvent.contextMenu(screen.getByText("api", { selector: "button" }), { clientX: 100, clientY: 100 });

describe("endpoint tree page controls", () => {
    // A closed menu cannot erase the identity or diagnostics of a pending prefix write.
    it("keeps deletion progress and failure context outside the dialog, then retries the same prefix", async () => {
        let finish!: (response: Response) => void; const original = fetcher.getMockImplementation()!;
        fetcher.mockImplementation((url: string, init: RequestInit) => init.method === "DELETE"
            ? new Promise<Response>(resolve => { finish = resolve; }) : original(url, init));
        show(); await screen.findByText("api", { selector: "button" }); openPrefixMenu();
        fireEvent.click(screen.getByRole("button", { name: "Delete" }));
        fireEvent.click(within(screen.getByRole("dialog", { hidden: true })).getByRole("button", { name: "Delete", hidden: true }));
        expect(await screen.findByText("Deleting recordings for https://example.test:443/api…")).toBeInTheDocument();
        expect(screen.queryByRole("dialog", { hidden: true })).not.toBeInTheDocument();
        openPrefixMenu(); expect(screen.getByRole("button", { name: "Delete" })).toBeDisabled();
        fireEvent.click(document.body);
        await act(async () => finish(reply({ error: "IN_USE", message: "Recordings are referenced by a campaign", request_id: "prefix-delete-request" }, 409)));
        const alert = await screen.findByRole("alert"); expect(alert).toHaveTextContent("https://example.test:443/api");
        expect(alert).toHaveTextContent("IN_USE"); expect(alert).toHaveTextContent("prefix-delete-request");
        fireEvent.contextMenu(screen.getByText(treeOriginFixture.origin, { selector: "button" }), { clientX: 100, clientY: 100 });
        fireEvent.click(document.body); expect(alert).toBeInTheDocument();
        fetcher.mockImplementation(original); fireEvent.click(screen.getByRole("button", { name: "Retry deletion" }));
        await waitFor(() => expect(writes()).toHaveLength(2));
        expect(writes()[1]![0]).toBe(writes()[0]![0]);
        expect(new URL(writes()[1]![0], "https://local.test").searchParams.get("path_prefix")).toBe("/api");
        await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    });
    it("keeps campaign-add progress and errors after its menu closes and retries the same target", async () => {
        let finish!: (response: Response) => void; const original = fetcher.getMockImplementation()!;
        fetcher.mockImplementation((url: string, init: RequestInit) => url.endsWith("/campaign-1/recordings")
            ? new Promise<Response>(resolve => { finish = resolve; }) : original(url, init));
        show(); await screen.findByText("api", { selector: "button" }); openPrefixMenu();
        fireEvent.click(screen.getByText("Add matching recordings")); fireEvent.click(await screen.findByRole("button", { name: campaignFixture.name }));
        expect(await screen.findByText("Adding recordings for https://example.test:443/api to campaign campaign-1…")).toBeInTheDocument();
        expect(screen.queryByRole("button", { name: "Add matching recordings" })).not.toBeInTheDocument();
        openPrefixMenu(); expect(screen.getByRole("button", { name: "Add matching recordings" })).toBeDisabled();
        fireEvent.click(document.body);
        await act(async () => finish(reply({ error: "ADD_FAILED", message: "Campaign update is unavailable", request_id: "prefix-add-request" }, 503)));
        const alert = await screen.findByRole("alert"); expect(alert).toHaveTextContent("https://example.test:443/api");
        expect(alert).toHaveTextContent("campaign-1"); expect(alert).toHaveTextContent("prefix-add-request");
        fireEvent.contextMenu(screen.getByText(treeOriginFixture.origin, { selector: "button" }), { clientX: 100, clientY: 100 });
        fireEvent.click(document.body); expect(alert).toBeInTheDocument();
        fetcher.mockImplementation(original); fireEvent.click(screen.getByRole("button", { name: "Retry adding recordings" }));
        await waitFor(() => expect(writes()).toHaveLength(2));
        expect(writes()[1]![0]).toBe(writes()[0]![0]); expect(writes()[1]![1].body).toBe(writes()[0]![1].body);
        await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    });
    it("keeps a failed quick-creation dialog and retries its original name, prefix and key", async () => {
        const original = fetcher.getMockImplementation()!;
        let lost = true;
        fetcher.mockImplementation(async (url: string, init: RequestInit) => {
            if (url === "/api/v1/campaigns/quick" && lost) throw new TypeError("lost receipt");
            return original(url, init);
        });
        show(); await screen.findByText("api", { selector: "button" }); openPrefixMenu();
        fireEvent.click(screen.getByText("Add matching recordings")); fireEvent.click(screen.getByText("+ Create campaign"));
        const dialog = screen.getByRole("dialog");
        fireEvent.change(within(dialog).getByRole("textbox", { name: "Campaign name" }), { target: { value: "Prefix campaign" } });
        fireEvent.click(within(dialog).getByRole("button", { name: "Create" }));
        const retry = await screen.findByRole("button", { name: "Retry same creation attempt" });
        expect(dialog).toBeInTheDocument(); expect(within(dialog).getByRole("textbox")).toHaveAttribute("readonly");
        const first = writes()[0]![1]; lost = false; fireEvent.click(retry);
        await screen.findByRole("link", { name: "Open created campaign" });
        expect(screen.queryByRole("dialog")).not.toBeInTheDocument(); expect(writes()).toHaveLength(2);
        expect(writes()[1]![1].body).toBe(first.body); expect(writes()[1]![1].headers).toEqual(first.headers);
        expect(JSON.parse(first.body).filter.path_prefix).toBe("/api");
        expect(writes().some(([url]) => String(url).endsWith("/start"))).toBe(false);
    });

    it("loads one page initially and merges successive pages only after explicit clicks", async () => {
        show(); await screen.findByText("api", { selector: "button" });
        expect(pageReads()).toHaveLength(1);
        expect(screen.getByText(/Partial tree/)).toHaveTextContent("Counts cover loaded pages only");
        expect(screen.queryByText("orders", { selector: "button" })).not.toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Load more endpoints" }));
        await screen.findByText("orders", { selector: "button" });
        expect(screen.getAllByText("api", { selector: "button" })).toHaveLength(1);
        expect(within(screen.getByText("api", { selector: "button" }).parentElement!).getByText("8", { selector: ".badge" })).toBeInTheDocument();
        expect(within(screen.getByText("/", { selector: "button" }).parentElement!).getByText("1", { selector: ".badge" })).toBeInTheDocument();
        expect(pageReads()).toHaveLength(2);
        fireEvent.click(screen.getByRole("button", { name: "Load more endpoints" }));
        await screen.findByText("http://other.test:80");
        expect(screen.queryByRole("button", { name: "Load more endpoints" })).not.toBeInTheDocument();
        expect(screen.getByText(/All currently available pages loaded/)).toBeInTheDocument();
        expect(pageReads().map(([url]) => new URL(url, "https://local.test").searchParams.get("offset"))).toEqual(["0", "50", "100"]);
        expect(fetcher.mock.calls.some(([url]) => url === "/api/v1/recordings/tree")).toBe(false);
    });
    it("keeps existing branches after a failed next page and retries that same offset explicitly", async () => {
        nextFailure = true; show(); await screen.findByText("api", { selector: "button" });
        fireEvent.click(screen.getByRole("button", { name: "Load more endpoints" }));
        await screen.findByRole("button", { name: "Retry next endpoint page" });
        expect(screen.getByRole("alert")).toHaveTextContent("Previously loaded endpoints remain visible");
        expect(screen.getByText("api", { selector: "button" })).toBeInTheDocument();
        expect(pageReads()).toHaveLength(2);
        nextFailure = false; fireEvent.click(screen.getByRole("button", { name: "Retry next endpoint page" }));
        await screen.findByText("orders", { selector: "button" });
        expect(pageReads().map(([url]) => new URL(url, "https://local.test").searchParams.get("offset"))).toEqual(["0", "50", "50"]);
        expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    });
    it("shows an initial read error instead of an empty corpus and supports manual recovery", async () => {
        initialFailure = true; show();
        await screen.findByRole("button", { name: "Retry endpoint tree" });
        expect(screen.queryByText("No endpoints")).not.toBeInTheDocument(); expect(pageReads()).toHaveLength(1);
        initialFailure = false; fireEvent.click(screen.getByRole("button", { name: "Retry endpoint tree" }));
        await screen.findByText("api", { selector: "button" }); expect(pageReads()).toHaveLength(2);
    });
    it("creates a campaign using the complete server prefix filter while only one page is visible", async () => {
        show(); await screen.findByText("api", { selector: "button" });
        openPrefixMenu(); fireEvent.click(screen.getByText("Add matching recordings")); fireEvent.click(screen.getByText("+ Create campaign"));
        fireEvent.change(screen.getByPlaceholderText("Enter campaign name"), { target: { value: "Paged scope" } });
        fireEvent.click(within(screen.getByRole("dialog", { hidden: true })).getByRole("button", { name: "Create", hidden: true }));
        await waitFor(() => expect(writes()).toHaveLength(1));
        expect(writes()[0]![0]).toBe("/api/v1/campaigns/quick");
        expect(JSON.parse(writes()[0]![1].body)).toEqual({ name: "Paged scope", filter: { scheme: "https", host: "example.test", port: 443, path_prefix: "/api" } });
        expect(pageReads()).toHaveLength(1);
    });
    it("adds every server-side prefix match to an existing campaign", async () => {
        show(); await screen.findByText("api", { selector: "button" });
        openPrefixMenu(); fireEvent.click(screen.getByText("Add matching recordings")); fireEvent.click(await screen.findByRole("button", { name: campaignFixture.name }));
        await waitFor(() => expect(writes()).toHaveLength(1));
        expect(writes()[0]![0]).toBe("/api/v1/campaigns/campaign-1/recordings");
        expect(JSON.parse(writes()[0]![1].body)).toEqual({ scheme: "https", host: "example.test", port: 443, path_prefix: "/api" });
        expect(pageReads()).toHaveLength(1);
    });
    it("deletes by server prefix, including unloaded matches, and invalidates the loaded tree page", async () => {
        show(); await screen.findByText("api", { selector: "button" });
        openPrefixMenu(); fireEvent.click(screen.getByRole("button", { name: "Delete" }));
        const dialog = screen.getByRole("dialog", { hidden: true });
        expect(dialog).toHaveTextContent("including matches outside the loaded pages");
        fireEvent.click(within(dialog).getByRole("button", { name: "Delete", hidden: true }));
        await waitFor(() => expect(writes()).toHaveLength(1));
        const request = writes()[0]!;
        expect(request[1].method).toBe("DELETE"); expect(request[1].body).toBeUndefined();
        const url = new URL(request[0], "https://local.test");
        expect(url.pathname).toBe("/api/v1/recordings/by-prefix");
        expect(Object.fromEntries(url.searchParams)).toEqual({ scheme: "https", host: "example.test", port: "443", path_prefix: "/api" });
        await waitFor(() => expect(pageReads()).toHaveLength(2));
        expect(pageReads().every(([url]) => String(url).endsWith("offset=0"))).toBe(true);
    });
});

// Campaign choice pagination must preserve loaded options and the complete prefix scope.
describe("endpoint campaign choices", () => {
    it("recovers the second page and adds recordings to the older campaign", async () => {
        const original = fetcher.getMockImplementation()!;
        const first = Array.from({ length: 50 }, (_, index) => ({ ...campaignFixture, id: `newer-${index}`, name: `Newer ${index}`, status: index === 0 ? "STOPPED" : "RUNNING" }));
        let finish!: (response: Response) => void;
        let nextAttempts = 0;
        fetcher.mockImplementation((raw: string, init: RequestInit) => {
            const url = new URL(raw, "https://local.test");
            if (url.pathname !== "/api/v1/campaigns") return original(raw, init);
            if (url.searchParams.get("offset") === "0") return Promise.resolve(reply(first));
            if (++nextAttempts === 1) return new Promise<Response>(resolve => { finish = resolve; });
            return Promise.resolve(reply([{ ...campaignFixture, name: "Older target", status: "CREATED" }]));
        });
        show(); await screen.findByText("api", { selector: "button" });
        openPrefixMenu(); fireEvent.click(screen.getByRole("button", { name: "Add matching recordings" }));
        expect(await screen.findByRole("button", { name: "Newer 0" })).toBeInTheDocument();
        expect(screen.queryByRole("button", { name: "Newer 1" })).not.toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Load more campaigns" }));
        expect(await screen.findByRole("button", { name: "Loading more campaigns…" })).toBeDisabled();
        await act(async () => finish(reply({ error: "CHOICES_FAILED", message: "History unavailable", request_id: "campaign-choice-page" }, 503)));
        expect(await screen.findByRole("alert")).toHaveTextContent("campaign-choice-page");
        expect(screen.getByRole("button", { name: "Newer 0" })).toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Retry campaign choices" }));
        expect(await screen.findByRole("button", { name: "Older target" })).toBeInTheDocument();
        expect(screen.queryByRole("alert")).not.toBeInTheDocument();
        const choiceReads = fetcher.mock.calls.filter(([raw]) => new URL(raw, "https://local.test").pathname === "/api/v1/campaigns");
        expect(choiceReads.map(([raw]) => Object.fromEntries(new URL(raw, "https://local.test").searchParams))).toEqual([
            { limit: "50", offset: "0" }, { limit: "50", offset: "50" }, { limit: "50", offset: "50" },
        ]);
        fireEvent.click(screen.getByRole("button", { name: "Older target" }));
        await waitFor(() => expect(writes()).toHaveLength(1));
        expect(writes()[0]![0]).toBe("/api/v1/campaigns/campaign-1/recordings");
        expect(JSON.parse(writes()[0]![1].body)).toEqual({ scheme: "https", host: "example.test", port: 443, path_prefix: "/api" });
    });
    it("shows an initial choice read error and allows a manual retry", async () => {
        const original = fetcher.getMockImplementation()!;
        let unavailable = true;
        fetcher.mockImplementation((raw: string, init: RequestInit) => new URL(raw, "https://local.test").pathname === "/api/v1/campaigns"
            ? Promise.resolve(unavailable ? reply({ error: "CHOICES_FAILED", message: "Unavailable", request_id: "choice-initial" }, 503) : reply([{ ...campaignFixture, status: "CREATED" }]))
            : original(raw, init));
        show(); await screen.findByText("api", { selector: "button" });
        openPrefixMenu(); fireEvent.click(screen.getByRole("button", { name: "Add matching recordings" }));
        expect(await screen.findByRole("alert")).toHaveTextContent("choice-initial");
        expect(screen.queryByText("No editable campaigns in the loaded pages.")).not.toBeInTheDocument();
        unavailable = false; fireEvent.click(screen.getByRole("button", { name: "Retry campaign choices" }));
        expect(await screen.findByRole("button", { name: campaignFixture.name })).toBeInTheDocument();
        expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    });
});

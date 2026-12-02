import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { Link, MemoryRouter, Route, Routes } from "react-router-dom";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import RecordingDetailPage from "@/pages/RecordingDetailPage";
import { recordingEntryID, recordingEntryPageFixture, recordingMetadataFixture } from "@/test/recording-entry-fixtures";
import type { RecordingEntryPageView } from "@/types/api";

const fetcher = vi.fn();
const writeText = vi.fn();
const response = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
let entryReply: (offset: number, init: RequestInit) => Response | Promise<Response>;
const entryCalls = () => fetcher.mock.calls.filter(([url]) => new URL(url, "https://local.test").pathname.endsWith("/entries"));
const curlCalls = () => fetcher.mock.calls.filter(([url]) => new URL(url, "https://local.test").pathname.endsWith("/curl"));

beforeEach(() => {
    entryReply = offset => response(recordingEntryPageFixture(offset));
    writeText.mockReset().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
    fetcher.mockReset().mockImplementation(async (url: string, init: RequestInit) => {
        const parsed = new URL(url, "https://local.test");
        if (parsed.pathname.endsWith("/entries")) return entryReply(Number(parsed.searchParams.get("offset")), init);
        if (parsed.pathname.endsWith("/curl")) {
            const index = parsed.searchParams.get("exchange_index");
            return response({ request_id: `request-${index}`, shell: "posix", command: `curl --url 'https://example.test/entry-${index}'` });
        }
        return response(recordingMetadataFixture);
    });
    vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());

function show() {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: Infinity }, mutations: { retry: false } } });
    const view = render(<QueryClientProvider client={client}><MemoryRouter initialEntries={[`/ui/recordings/${recordingEntryID}`]} basename="/ui">
        <Link to="/recordings/another-recording">Open another recording</Link>
        <Routes><Route path="/recordings/:id" element={<RecordingDetailPage />} /></Routes>
    </MemoryRouter></QueryClientProvider>);
    return { ...view, client };
}

describe("recording page workflow", () => {
    it("loads metadata and one page separately, navigates both ways and never accumulates exchanges", async () => {
        const view = show();
        try {
            await screen.findByRole("checkbox", { name: "Expand exchange 1" });
            expect(fetcher).toHaveBeenCalledTimes(2);
            expect(String(fetcher.mock.calls[0]![0])).not.toContain("include_entries=true");
            expect(screen.getAllByRole("checkbox")).toHaveLength(20);
            expect(screen.getAllByRole("option")).toHaveLength(20);
            expect(screen.getByRole("button", { name: "Previous" })).toBeDisabled();
            fireEvent.click(screen.getByRole("button", { name: "Next" }));
            await screen.findByRole("checkbox", { name: "Expand exchange 21" });
            expect(screen.queryByRole("checkbox", { name: "Expand exchange 1" })).not.toBeInTheDocument();
            expect(screen.getAllByRole("checkbox")).toHaveLength(20);
            expect(screen.getByRole("region", { name: "Recording entries" })).toHaveTextContent("Entries 21–40.");
            fireEvent.click(screen.getByRole("button", { name: "Next" }));
            await screen.findByRole("checkbox", { name: "Expand exchange 41" });
            expect(screen.getAllByRole("checkbox")).toHaveLength(3);
            expect(screen.getByRole("button", { name: "Next" })).toBeDisabled();
            fireEvent.click(screen.getByRole("button", { name: "Previous" }));
            await screen.findByRole("checkbox", { name: "Expand exchange 21" });
            expect(entryCalls().map(([url]) => new URL(url, "https://local.test").searchParams.get("offset"))).toEqual(["0", "20", "40", "20"]);
            expect(entryCalls().every(([url]) => url.includes("limit=20&") && url.includes("max_body_bytes=65536"))).toBe(true);
            await waitFor(() => expect(view.client.getQueryCache().findAll({ queryKey: ["recordings", "entries"] })).toHaveLength(1));
            expect(fetcher.mock.calls.filter(([url]) => !String(url).includes("/entries?"))).toHaveLength(1);
        } finally { view.unmount(); view.client.clear(); }
    });

    it("exports the original exchange index on later pages and clears the previous page's command", async () => {
        const view = show();
        try {
            await screen.findByRole("button", { name: "Copy cURL" });
            fireEvent.click(screen.getByRole("button", { name: "Copy cURL" }));
            await screen.findByLabelText("cURL command");
            fireEvent.click(screen.getByRole("button", { name: "Next" }));
            await screen.findByRole("checkbox", { name: "Expand exchange 21" });
            expect(screen.queryByLabelText("cURL command")).not.toBeInTheDocument();
            expect(screen.getByRole("option", { name: "#23 POST /entry-22" })).toHaveValue("2");
            fireEvent.change(screen.getByLabelText("cURL request"), { target: { value: "2" } });
            fireEvent.click(screen.getByRole("button", { name: "Copy cURL" }));
            await waitFor(() => expect(writeText).toHaveBeenLastCalledWith("curl --url 'https://example.test/entry-22'"));
            expect(curlCalls().map(([url]) => new URL(url, "https://local.test").searchParams.get("exchange_index"))).toEqual(["0", "22"]);
            fireEvent.click(screen.getByRole("button", { name: "Next" }));
            await screen.findByRole("checkbox", { name: "Expand exchange 41" });
            fireEvent.change(screen.getByLabelText("cURL request"), { target: { value: "2" } });
            fireEvent.click(screen.getByRole("button", { name: "Copy cURL" }));
            await waitFor(() => expect(writeText).toHaveBeenLastCalledWith("curl --url 'https://example.test/entry-42'"));
            expect(curlCalls()[2]![0]).toContain("exchange_index=42");
        } finally { view.unmount(); view.client.clear(); }
    });

    it("keeps metadata visible on a page error and retries only after an explicit action", async () => {
        let rejected = true;
        entryReply = offset => offset === 20 && rejected ? response({ error: "DB_ERROR", message: "Could not read this page", request_id: "entry-page-error" }, 500) : response(recordingEntryPageFixture(offset));
        const view = show();
        try {
            await screen.findByRole("checkbox", { name: "Expand exchange 1" });
            fireEvent.click(screen.getByRole("button", { name: "Next" }));
            expect(await screen.findByRole("alert")).toHaveTextContent("Could not read this page (DB_ERROR)");
            expect(screen.getByRole("alert")).toHaveTextContent("entry-page-error");
            expect(screen.getByRole("heading", { name: "Recording" })).toBeInTheDocument();
            expect(screen.getByText(recordingEntryID)).toBeInTheDocument();
            expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
            expect(screen.queryByRole("button", { name: "Copy cURL" })).not.toBeInTheDocument();
            expect(screen.getByRole("button", { name: "Previous" })).toBeEnabled();
            expect(screen.getByRole("button", { name: "Next" })).toBeDisabled();
            expect(entryCalls()).toHaveLength(2);
            rejected = false;
            fireEvent.click(screen.getByRole("button", { name: "Retry loading entries" }));
            await screen.findByRole("checkbox", { name: "Expand exchange 21" });
            expect(entryCalls()).toHaveLength(3);
            expect(screen.queryByRole("alert")).not.toBeInTheDocument();
        } finally { view.unmount(); view.client.clear(); }
    });

    it("can return from a pending page, aborts it and ignores its late response", async () => {
        let finish!: (value: Response) => void;
        entryReply = offset => offset === 20 ? new Promise<Response>(resolve => { finish = resolve; }) : response(recordingEntryPageFixture(offset));
        const view = show();
        try {
            await screen.findByRole("checkbox", { name: "Expand exchange 1" });
            fireEvent.click(screen.getByRole("button", { name: "Next" }));
            await waitFor(() => expect(entryCalls()).toHaveLength(2));
            expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
            expect(screen.getByRole("button", { name: "Next" })).toBeDisabled();
            const signal = entryCalls()[1]![1].signal as AbortSignal;
            fireEvent.click(screen.getByRole("button", { name: "Previous" }));
            await screen.findByRole("checkbox", { name: "Expand exchange 1" });
            expect(signal.aborted).toBe(true);
            await act(async () => { finish(response(recordingEntryPageFixture(20))); });
            expect(screen.queryByRole("checkbox", { name: "Expand exchange 21" })).not.toBeInTheDocument();
            expect(screen.queryByRole("alert")).not.toBeInTheDocument();
        } finally { view.unmount(); view.client.clear(); }
    });

    it.each(["unmount", "navigation"])("aborts a pending entry read on %s", async reason => {
        entryReply = (_offset, init) => new Promise((_resolve, reject) => init.signal!.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError"))));
        const view = show();
        try {
            await waitFor(() => expect(entryCalls()).toHaveLength(1));
            const signal = entryCalls()[0]![1].signal as AbortSignal;
            if (reason === "unmount") view.unmount();
            else fireEvent.click(screen.getByRole("link", { name: "Open another recording" }));
            await waitFor(() => expect(signal.aborted).toBe(true));
            expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
        } finally { view.unmount(); view.client.clear(); }
    });

    it("starts another recording at its first page after navigating from a later page", async () => {
        fetcher.mockImplementation(async (url: string) => {
            const parsed = new URL(url, "https://local.test");
            const id = parsed.pathname.split("/")[4]!;
            return parsed.pathname.endsWith("/entries")
                ? response({ ...recordingEntryPageFixture(Number(parsed.searchParams.get("offset"))), recording_id: id })
                : response({ ...recordingMetadataFixture, id });
        });
        const view = show();
        try {
            await screen.findByRole("checkbox", { name: "Expand exchange 1" });
            fireEvent.click(screen.getByRole("button", { name: "Next" }));
            await screen.findByRole("checkbox", { name: "Expand exchange 21" });
            fireEvent.click(screen.getByRole("link", { name: "Open another recording" }));
            await screen.findByText("another-recording");
            await screen.findByRole("checkbox", { name: "Expand exchange 1" });
            expect(screen.queryByRole("checkbox", { name: "Expand exchange 21" })).not.toBeInTheDocument();
            expect(screen.getByRole("button", { name: "Previous" })).toBeDisabled();
            expect(entryCalls()[2]![0]).toBe("/api/v1/recordings/another-recording/entries?limit=20&offset=0&max_body_bytes=65536");
        } finally { view.unmount(); view.client.clear(); }
    });

    it("shows the metadata error and waits for a successful retry before requesting entries", async () => {
        let rejected = true;
        fetcher.mockImplementation(async (url: string) => {
            if (url.includes("/entries?")) return response(recordingEntryPageFixture());
            return rejected ? response({ error: "GET_FAILED", message: "Recording metadata is unavailable", request_id: "metadata-error" }, 500) : response(recordingMetadataFixture);
        });
        const view = show();
        try {
            expect(await screen.findByRole("alert")).toHaveTextContent("metadata-error");
            expect(entryCalls()).toHaveLength(0);
            expect(screen.getByRole("link", { name: "Back to recordings" })).toBeInTheDocument();
            rejected = false;
            fireEvent.click(screen.getByRole("button", { name: "Retry loading recording" }));
            await screen.findByRole("checkbox", { name: "Expand exchange 1" });
            expect(entryCalls()).toHaveLength(1);
            expect(screen.queryByRole("alert")).not.toBeInTheDocument();
        } finally { view.unmount(); view.client.clear(); }
    });

    it.each([
        (page: RecordingEntryPageView) => ({ ...page, recording_id: "wrong-recording" }),
        (page: RecordingEntryPageView) => ({ ...page, offset: 20 }),
        (page: RecordingEntryPageView) => ({ ...page, next_offset: 40 }),
    ])("rejects a mismatched page before showing any requests or export controls", async corrupt => {
        entryReply = offset => response(corrupt(recordingEntryPageFixture(offset)));
        const view = show();
        try {
            expect(await screen.findByRole("alert")).toHaveTextContent("invalid recording entry page");
            expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
            expect(screen.queryByRole("button", { name: "Copy cURL" })).not.toBeInTheDocument();
            expect(screen.getByRole("region", { name: "Recording purpose" })).toBeInTheDocument();
        } finally { view.unmount(); view.client.clear(); }
    });

    it("renders literal body previews and every truncation flag without a full-body fallback", async () => {
        const page = recordingEntryPageFixture(0, 3);
        const literal = '{ "n":9007199254740993,"n":1.00,"html":"<img src=x onerror=alert(1)>" }\r\n';
        page.items[0]!.request = { ...page.items[0]!.request, body_b64: btoa(literal), body_truncated: true };
        page.items[0]!.response = { status: 200, body_b64: "", body_truncated: true };
        page.items[1]!.request = { ...page.items[1]!.request, body_b64: "4g==", body_truncated: true };
        page.items[1]!.response = { status: 200, body_b64: "AAE=", body_truncated: true };
        page.items[2]!.request = { method: "GET", path: "/missing", body_truncated: true };
        entryReply = () => response(page);
        const view = show();
        try {
            await screen.findByRole("checkbox", { name: "Expand exchange 1" });
            for (const checkbox of screen.getAllByRole("checkbox")) fireEvent.click(checkbox);
            const section = screen.getByRole("region", { name: "Recording entries" });
            expect(section.querySelector("code")!.textContent).toBe(literal);
            expect(section.querySelector("img")).toBeNull();
            expect(within(section).getAllByText("Body was truncated")).toHaveLength(5);
            for (const label of ["(empty body)", "(invalid body encoding)", "(binary data)", "(body unavailable)"]) expect(within(section).getByText(label)).toBeInTheDocument();
            expect(section).toHaveTextContent("64 KiB");
            expect(fetcher).toHaveBeenCalledTimes(2);
        } finally { view.unmount(); view.client.clear(); }
    });

    it("distinguishes an empty terminal page from a loading failure", async () => {
        entryReply = () => response(recordingEntryPageFixture(0, 0));
        const view = show();
        try {
            await screen.findByText("No entries on this page.");
            expect(screen.queryByRole("alert")).not.toBeInTheDocument();
            expect(screen.getByRole("button", { name: "Copy cURL" })).toBeDisabled();
            expect(screen.getByRole("button", { name: "Next" })).toBeDisabled();
            expect(screen.getByRole("button", { name: "Previous" })).toBeDisabled();
        } finally { view.unmount(); view.client.clear(); }
    });

    it("refreshes only the current page to discover appended exchanges without changing original indexes", async () => {
        let total = 20;
        entryReply = offset => response(recordingEntryPageFixture(offset, total));
        const view = show();
        try {
            await screen.findByRole("checkbox", { name: "Expand exchange 1" });
            expect(screen.getByRole("button", { name: "Next" })).toBeDisabled();
            total = 21;
            fireEvent.click(screen.getByRole("button", { name: "Refresh entries" }));
            await waitFor(() => expect(screen.getByRole("button", { name: "Next" })).toBeEnabled());
            expect(screen.getAllByRole("checkbox")).toHaveLength(20);
            expect(entryCalls()).toHaveLength(2);
            fireEvent.click(screen.getByRole("button", { name: "Next" }));
            await screen.findByRole("checkbox", { name: "Expand exchange 21" });
            expect(screen.getAllByRole("checkbox")).toHaveLength(1);
            fireEvent.click(screen.getByRole("button", { name: "Copy cURL" }));
            await waitFor(() => expect(curlCalls()).toHaveLength(1));
            expect(curlCalls()[0]![0]).toContain("exchange_index=20");
        } finally { view.unmount(); view.client.clear(); }
    });
});

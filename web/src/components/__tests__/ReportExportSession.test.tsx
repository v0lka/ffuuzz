import { StrictMode } from "react";
import { createMemoryRouter, RouterProvider } from "react-router-dom";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import FindingsPage from "@/pages/FindingsPage";
import type { FindingsExportFilter } from "@/types/api";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { render, screen, fireEvent, act, waitFor } from "@testing-library/react";
import { ReportExport } from "@/components/ReportExport";
import { downloadBlob } from "@/utils/download";
import { requireAPIToken, setAPIToken } from "@/api/access";
vi.mock("@/utils/download", () => ({ downloadBlob: vi.fn() }));
beforeEach(() => vi.mocked(downloadBlob).mockClear());
afterEach(() => {
    setAPIToken("");
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
});
it("closes the old export session when semantic filters change and starts new filters at zero only on a click", async () => {
    const fetchMock = vi.fn().mockImplementation(async () =>
        Response.json({
            format: "json",
            mime_type: "application/json",
            content: "[]",
            redacted: true,
            next_offset: 50,
        }),
    );
    vi.stubGlobal("fetch", fetchMock);
    const page = render(<ReportExport mode="findings" filter={{ status: "CONFIRMED", severity: "HIGH" }} />);
    fireEvent.click(screen.getByRole("button", { name: "Export findings" }));
    fireEvent.click(screen.getByRole("button", { name: "Download findings batch" }));
    await screen.findByRole("button", { name: "Download next findings batch" });
    page.rerender(<ReportExport mode="findings" filter={{ severity: "HIGH", status: "CONFIRMED" }} />);
    expect(screen.getByRole("button", { name: "Download next findings batch" })).toBeInTheDocument();
    page.rerender(<ReportExport mode="findings" filter={{ severity: "HIGH", status: "UNCONFIRMED" }} />);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(fetchMock).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: "Export findings" }));
    fireEvent.click(screen.getByRole("button", { name: "Download findings batch" }));
    await screen.findByRole("button", { name: "Download next findings batch" });
    const urls = fetchMock.mock.calls.map(([url]) => new URL(url, "https://local.test"));
    expect(urls.map((url) => url.searchParams.get("status"))).toEqual(["CONFIRMED", "UNCONFIRMED"]);
    expect(urls.map((url) => url.searchParams.get("offset"))).toEqual(["0", "0"]);
});
it("cancels pending work on a changed filter, ignores the late response and never auto-exports the new scope", async () => {
    let finishOld!: (response: Response) => void;
    const fetchMock = vi.fn().mockImplementationOnce(
        () =>
            new Promise<Response>((resolve) => {
                finishOld = resolve;
            }),
    );
    vi.stubGlobal("fetch", fetchMock);
    const page = render(<ReportExport mode="findings" filter={{ status: "CONFIRMED" }} />);
    fireEvent.click(screen.getByRole("button", { name: "Export findings" }));
    fireEvent.click(screen.getByRole("button", { name: "Download findings batch" }));
    const signal = fetchMock.mock.calls[0]![1].signal as AbortSignal;
    page.rerender(<ReportExport mode="findings" filter={{ status: "UNCONFIRMED" }} />);
    expect(signal.aborted).toBe(true);
    expect(screen.queryByRole("dialog")).toBeNull();
    await act(async () =>
        finishOld(
            Response.json({
                format: "json",
                mime_type: "application/json",
                content: "[]",
                redacted: true,
                next_offset: 50,
            }),
        ),
    );
    expect(downloadBlob).not.toHaveBeenCalled();
    expect(fetchMock).toHaveBeenCalledTimes(1);
});
it.each(["button", "escape", "backdrop", "native-close"])(
    "%s cancels one read, ignores its late success and permits exactly one new download",
    async (method) => {
        let finishOld!: (response: Response) => void, finishNew!: (response: Response) => void;
        const fetchMock = vi
            .fn()
            .mockImplementationOnce(
                () =>
                    new Promise<Response>((resolve) => {
                        finishOld = resolve;
                    }),
            )
            .mockImplementationOnce(
                () =>
                    new Promise<Response>((resolve) => {
                        finishNew = resolve;
                    }),
            );
        vi.stubGlobal("fetch", fetchMock);
        render(<ReportExport mode="campaign" campaignId="synthetic-campaign" />);
        fireEvent.click(screen.getByRole("button", { name: "Export report" }));
        fireEvent.click(screen.getByRole("button", { name: "Download report" }));
        fireEvent.click(screen.getByRole("button", { name: "Download report" }));
        expect(fetchMock).toHaveBeenCalledTimes(1);
        const signal = fetchMock.mock.calls[0]![1].signal as AbortSignal;
        const dialog = screen.getByRole("dialog");
        if (method === "button") fireEvent.click(screen.getByRole("button", { name: "Cancel export" }));
        else if (method === "backdrop") fireEvent.click(screen.getByRole("button", { name: "Close report export" }));
        else if (method === "escape") fireEvent(dialog, new Event("cancel", { cancelable: true }));
        else {
            (dialog as HTMLDialogElement).close();
            fireEvent(dialog, new Event("close"));
        }
        expect(screen.queryByRole("dialog")).toBeNull();
        expect(signal.aborted).toBe(true);
        fireEvent.click(screen.getByRole("button", { name: "Export report" }));
        fireEvent.click(screen.getByRole("button", { name: "Download report" }));
        expect(fetchMock).toHaveBeenCalledTimes(2);
        await act(async () => finishOld(new Response("discarded old report")));
        expect(downloadBlob).not.toHaveBeenCalled();
        expect(screen.getByRole("button", { name: "Cancel export" })).toBeEnabled();
        await act(async () => finishNew(new Response("fresh report")));
        expect(downloadBlob).toHaveBeenCalledTimes(1);
        expect(await vi.mocked(downloadBlob).mock.calls[0]![0].text()).toBe("fresh report");
        expect(screen.getByText(/Campaign report downloaded/)).toBeInTheDocument();
    },
);
it("ignores an old failed request after cancelling and reopening", async () => {
    let failOld!: (error: Error) => void, finishNew!: (response: Response) => void;
    const fetchMock = vi
        .fn()
        .mockImplementationOnce(
            () =>
                new Promise<Response>((_, reject) => {
                    failOld = reject;
                }),
        )
        .mockImplementationOnce(
            () =>
                new Promise<Response>((resolve) => {
                    finishNew = resolve;
                }),
        );
    vi.stubGlobal("fetch", fetchMock);
    render(<ReportExport mode="campaign" campaignId="synthetic-campaign" />);
    fireEvent.click(screen.getByRole("button", { name: "Export report" }));
    fireEvent.click(screen.getByRole("button", { name: "Download report" }));
    fireEvent.click(screen.getByRole("button", { name: "Cancel export" }));
    fireEvent.click(screen.getByRole("button", { name: "Export report" }));
    fireEvent.click(screen.getByRole("button", { name: "Download report" }));
    await act(async () => failOld(new Error("Old failure must not appear")));
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.getByRole("button", { name: "Cancel export" })).toBeEnabled();
    await act(async () => finishNew(new Response("fresh report")));
    expect(downloadBlob).toHaveBeenCalledTimes(1);
});

it("preserves report options through programmatic native close during authentication and temporary unavailability", () => {
    vi.spyOn(HTMLDialogElement.prototype, "close").mockImplementation(function (this: HTMLDialogElement) {
        this.open = false;
        this.dispatchEvent(new Event("close"));
    });
    const page = render(<ReportExport mode="campaign" campaignId="synthetic-campaign" />);
    fireEvent.click(screen.getByRole("button", { name: "Export report" }));
    fireEvent.change(screen.getByLabelText("Report title"), { target: { value: "Retained title" } });
    act(() => requireAPIToken());
    expect(screen.getByLabelText("Report title")).toHaveValue("Retained title");
    expect(screen.queryByRole("dialog")).toBeNull();
    act(() => setAPIToken("synthetic-token"));
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect(screen.getByLabelText("Report title")).toHaveValue("Retained title");
    page.rerender(<ReportExport mode="campaign" campaignId="synthetic-campaign" available={false} />);
    expect(screen.queryByRole("dialog")).toBeNull();
    page.rerender(<ReportExport mode="campaign" campaignId="synthetic-campaign" />);
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect(screen.getByLabelText("Report title")).toHaveValue("Retained title");
});

it.each([
    ["campaign_id", "synthetic-campaign"],
    ["type", "SERVER_ERROR"],
    ["status", "CONFIRMED"],
    ["since", "2026-11-30T00:00:00Z"],
    ["severity", "HIGH"],
    ["review_label", "true_positive"],
    ["review_priority", "0"],
] as const)("starts a fresh session when %s changes", async (field, value) => {
    const fetcher = vi.fn(async (_url: string, _init?: RequestInit) =>
        Response.json({
            format: "json",
            mime_type: "application/json",
            content: "[]",
            redacted: true,
            next_offset: 50,
        }),
    );
    vi.stubGlobal("fetch", fetcher);
    const page = render(<ReportExport mode="findings" filter={{}} />);
    fireEvent.click(screen.getByRole("button", { name: "Export findings" }));
    fireEvent.click(screen.getByRole("button", { name: "Download findings batch" }));
    await screen.findByRole("button", { name: "Download next findings batch" });
    page.rerender(<ReportExport mode="findings" filter={{ [field]: value }} />);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(fetcher).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: "Export findings" }));
    fireEvent.click(screen.getByRole("button", { name: "Download findings batch" }));
    await screen.findByRole("button", { name: "Download next findings batch" });
    const url = new URL(fetcher.mock.calls[1]![0] as string, "https://local.test");
    expect(url.searchParams.get(field)).toBe(value);
    expect(url.searchParams.get("offset")).toBe("0");
});
it("keeps an equivalent empty filter and ignores list pagination in export identity", async () => {
    const fetcher = vi.fn(async (_url: string, _init?: RequestInit) =>
        Response.json({
            format: "json",
            mime_type: "application/json",
            content: "[]",
            redacted: true,
            next_offset: 50,
        }),
    );
    vi.stubGlobal("fetch", fetcher);
    const page = render(<ReportExport mode="findings" filter={{}} />);
    fireEvent.click(screen.getByRole("button", { name: "Export findings" }));
    fireEvent.click(screen.getByRole("button", { name: "Download findings batch" }));
    await screen.findByRole("button", { name: "Download next findings batch" });
    page.rerender(<ReportExport mode="findings" filter={{ status: "", review_priority: undefined }} />);
    expect(screen.getByRole("button", { name: "Download next findings batch" })).toBeEnabled();
    const fromList: FindingsExportFilter & { offset: number; limit: number } = { offset: 20, limit: 20 };
    page.rerender(<ReportExport mode="findings" filter={fromList} />);
    fireEvent.click(screen.getByRole("button", { name: "Download next findings batch" }));
    await waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    const url = new URL(fetcher.mock.calls[1]![0] as string, "https://local.test");
    expect(url.searchParams.get("offset")).toBe("50");
    expect(url.searchParams.get("limit")).toBe("50");
});
it.each([
    { campaignId: "new-campaign", protocol: "http" as const },
    { campaignId: "synthetic-campaign", protocol: "grpc" as const },
])("cancels a report when its source changes to %j", async (next) => {
    const fetcher = vi.fn((_url: string, _init?: RequestInit) => new Promise<Response>(() => {}));
    vi.stubGlobal("fetch", fetcher);
    const page = render(<ReportExport mode="campaign" campaignId="synthetic-campaign" />);
    fireEvent.click(screen.getByRole("button", { name: "Export report" }));
    fireEvent.click(screen.getByRole("button", { name: "Download report" }));
    const signal = fetcher.mock.calls[0]![1]?.signal as AbortSignal;
    page.rerender(<ReportExport mode="campaign" {...next} />);
    expect(signal.aborted).toBe(true);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(fetcher).toHaveBeenCalledTimes(1);
});
it("treats omitted protocol as HTTP and preserves report options", () => {
    const page = render(<ReportExport mode="campaign" campaignId="synthetic-campaign" />);
    fireEvent.click(screen.getByRole("button", { name: "Export report" }));
    fireEvent.change(screen.getByLabelText("Report title"), { target: { value: "Retained report title" } });
    page.rerender(<ReportExport mode="campaign" campaignId="synthetic-campaign" protocol="http" />);
    expect(screen.getByLabelText("Report title")).toHaveValue("Retained report title");
});
it("resets exhausted finding exports on a changed filter", async () => {
    const fetcher = vi.fn(async (_url: string, _init?: RequestInit) =>
        Response.json({ format: "json", mime_type: "application/json", content: "[]", redacted: true }),
    );
    vi.stubGlobal("fetch", fetcher);
    const page = render(<ReportExport mode="findings" filter={{ status: "CONFIRMED" }} />);
    fireEvent.click(screen.getByRole("button", { name: "Export findings" }));
    fireEvent.click(screen.getByRole("button", { name: "Download findings batch" }));
    await screen.findByRole("button", { name: "All batches downloaded" });
    page.rerender(<ReportExport mode="findings" filter={{ status: "UNCONFIRMED" }} />);
    fireEvent.click(screen.getByRole("button", { name: "Export findings" }));
    expect(screen.getByRole("button", { name: "Download findings batch" })).toBeEnabled();
    expect(fetcher).toHaveBeenCalledTimes(1);
});
it("ends the old session when changing between campaign and findings export", async () => {
    const fetcher = vi.fn((_url: string, _init?: RequestInit) => new Promise<Response>(() => {}));
    vi.stubGlobal("fetch", fetcher);
    const page = render(<ReportExport mode="findings" filter={{}} />);
    fireEvent.click(screen.getByRole("button", { name: "Export findings" }));
    fireEvent.click(screen.getByRole("button", { name: "Download findings batch" }));
    const signal = fetcher.mock.calls[0]![1]?.signal as AbortSignal;
    page.rerender(<ReportExport mode="campaign" campaignId="synthetic-campaign" />);
    expect(signal.aborted).toBe(true);
    expect(screen.queryByRole("dialog")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Export report" }));
    expect(screen.getByLabelText("Report format")).toHaveValue("html");
    expect(fetcher).toHaveBeenCalledTimes(1);
});
it.each(["http", "grpc"] as const)("cancels a %s report while its body is being read", async (protocol) => {
    let finish!: (blob: Blob) => void;
    const response = new Response("unused");
    const read = vi.spyOn(response, "blob").mockImplementation(
        () =>
            new Promise<Blob>((resolve) => {
                finish = resolve;
            }),
    );
    const fetcher = vi.fn(async (_url: string, _init?: RequestInit) => response);
    vi.stubGlobal("fetch", fetcher);
    render(<ReportExport mode="campaign" campaignId="synthetic-campaign" protocol={protocol} />);
    fireEvent.click(screen.getByRole("button", { name: "Export report" }));
    fireEvent.click(screen.getByRole("button", { name: "Download report" }));
    await waitFor(() => expect(read).toHaveBeenCalledTimes(1));
    const signal = fetcher.mock.calls[0]![1]?.signal as AbortSignal;
    fireEvent.click(screen.getByRole("button", { name: "Cancel export" }));
    expect(signal.aborted).toBe(true);
    await act(async () => finish(new Blob(["late private report"])));
    expect(downloadBlob).not.toHaveBeenCalled();
    expect(screen.queryByRole("dialog")).toBeNull();
});
it("cancels findings while decoding a late response body", async () => {
    let finish!: (value: unknown) => void;
    const response = new Response("unused");
    const read = vi.spyOn(response, "json").mockImplementation(
        () =>
            new Promise((resolve) => {
                finish = resolve;
            }),
    );
    const fetcher = vi.fn(async (_url: string, _init?: RequestInit) => response);
    vi.stubGlobal("fetch", fetcher);
    render(<ReportExport mode="findings" filter={{}} />);
    fireEvent.click(screen.getByRole("button", { name: "Export findings" }));
    fireEvent.click(screen.getByRole("button", { name: "Download findings batch" }));
    await waitFor(() => expect(read).toHaveBeenCalledTimes(1));
    const signal = fetcher.mock.calls[0]![1]?.signal as AbortSignal;
    fireEvent.click(screen.getByRole("button", { name: "Cancel export" }));
    expect(signal.aborted).toBe(true);
    await act(async () =>
        finish({ format: "json", mime_type: "application/json", content: "[]", redacted: true, next_offset: 50 }),
    );
    expect(downloadBlob).not.toHaveBeenCalled();
});
it("preserves export ownership under StrictMode and cancels only the selected request", async () => {
    const fetcher = vi.fn((_url: string, _init?: RequestInit) => new Promise<Response>(() => {}));
    vi.stubGlobal("fetch", fetcher);
    render(
        <StrictMode>
            <ReportExport mode="campaign" campaignId="synthetic-campaign" />
        </StrictMode>,
    );
    fireEvent.click(screen.getByRole("button", { name: "Export report" }));
    fireEvent.click(screen.getByRole("button", { name: "Download report" }));
    expect(fetcher).toHaveBeenCalledTimes(1);
    const signal = fetcher.mock.calls[0]![1]?.signal as AbortSignal;
    expect(signal.aborted).toBe(false);
    fireEvent.click(screen.getByRole("button", { name: "Cancel export" }));
    expect(signal.aborted).toBe(true);
});
it("closes a finding export when router Back restores a different list filter", async () => {
    const fetcher = vi.fn(async (raw: string) =>
        new URL(raw, "https://local.test").pathname.endsWith("/findings/export")
            ? Response.json({
                  format: "json",
                  mime_type: "application/json",
                  content: "[]",
                  redacted: true,
                  next_offset: 50,
              })
            : Response.json([]),
    );
    vi.stubGlobal("fetch", fetcher);
    const router = createMemoryRouter([{ path: "/findings", element: <FindingsPage /> }], {
        initialEntries: ["/findings?status=UNCONFIRMED", "/findings?status=CONFIRMED"],
    });
    const client = new QueryClient({
        defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } },
    });
    render(
        <QueryClientProvider client={client}>
            <RouterProvider router={router} />
        </QueryClientProvider>,
    );
    fireEvent.click(await screen.findByRole("button", { name: "Export findings" }));
    fireEvent.click(screen.getByRole("button", { name: "Download findings batch" }));
    await screen.findByRole("button", { name: "Download next findings batch" });
    await act(async () => router.navigate(-1));
    expect(router.state.location.search).toBe("?status=UNCONFIRMED");
    expect(screen.queryByRole("dialog")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Export findings" }));
    fireEvent.click(screen.getByRole("button", { name: "Download findings batch" }));
    await screen.findByRole("button", { name: "Download next findings batch" });
    const requests = fetcher.mock.calls
        .map(([raw]) => new URL(raw, "https://local.test"))
        .filter((url) => url.pathname.endsWith("/findings/export"));
    expect(requests.map((url) => [url.searchParams.get("status"), url.searchParams.get("offset")])).toEqual([
        ["CONFIRMED", "0"],
        ["UNCONFIRMED", "0"],
    ]);
});

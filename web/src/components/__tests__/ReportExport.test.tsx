import { beforeEach, afterEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import { ReportExport } from "@/components/ReportExport";
import { setAPIToken } from "@/api/access";
import { downloadBlob } from "@/utils/download";

vi.mock("@/utils/download", () => ({ downloadBlob: vi.fn() }));
const fetchMock = vi.fn();

beforeEach(() => { fetchMock.mockReset(); vi.mocked(downloadBlob).mockClear(); vi.stubGlobal("fetch", fetchMock); });
afterEach(() => {
    setAPIToken("");
    vi.unstubAllGlobals();
});

describe("report export", () => {
    it.each(["json", "csv", "markdown", "html", "pdf"])("downloads %s through the campaign snapshot endpoint", async format => {
        const blob = new Blob([format === "pdf" ? "%PDF-1.4" : "report"], { type: format === "pdf" ? "application/pdf" : "text/plain" });
        fetchMock.mockResolvedValueOnce({ ok: true, status: 200, blob: async () => blob });
        render(<ReportExport mode="campaign" campaignId="c1" />);
        fireEvent.click(screen.getByRole("button", { name: "Export report" }));
        fireEvent.change(screen.getByLabelText("Report format"), { target: { value: format } });
        fireEvent.change(screen.getByLabelText("Report template"), { target: { value: "technical" } });
        expect(screen.getByLabelText("Report section: Summary")).not.toBeChecked();
        fireEvent.click(screen.getByLabelText("Report section: Evidence receipts"));
        fireEvent.click(screen.getByRole("button", { name: "Download report" }));
        await screen.findByText(/Campaign report downloaded/);
        const [url, request] = fetchMock.mock.calls[0]!;
        expect(url).toBe("/api/v1/campaigns/c1/report");
        expect(request.method).toBe("POST");
        expect(JSON.parse(request.body)).toEqual({ format, preset: "technical", sections: ["findings", "reproduction"], artifact_mode: "none" });
        expect(downloadBlob).toHaveBeenCalledWith(blob, `ffuuzz-c1.${format === "markdown" ? "md" : format}`);
        expect(document.querySelector("iframe")).toBeNull();
    });

    it.each(["json", "csv", "markdown", "html", "pdf"])("keeps customized redacted %s reports as inert downloads with explicit section order", async format => {
        const blob = new Blob(["server-rendered report"]);
        fetchMock.mockResolvedValueOnce({ ok: true, status: 200, blob: async () => blob });
        render(<ReportExport mode="campaign" campaignId="c1" />);
        fireEvent.click(screen.getByRole("button", { name: "Export report" }));
        fireEvent.change(screen.getByLabelText("Report format"), { target: { value: format } });
        fireEvent.change(screen.getByLabelText("Report artifact content"), { target: { value: "redacted" } });
        expect(screen.getByText(/Exact reproduction without those bodies is not possible/)).toBeInTheDocument();
        expect(screen.getByText(/100 findings, 4 MiB of input artifacts and 8 MiB of output/)).toBeInTheDocument();
        fireEvent.click(screen.getByText("Report headings and author"));
        fireEvent.change(screen.getByLabelText("Report title"), { target: { value: "Отчёт <b>literal</b>" } });
        fireEvent.change(screen.getByLabelText("Report author"), { target: { value: "QA team" } });
        fireEvent.change(screen.getByLabelText("Findings section title"), { target: { value: "Подтверждённые находки" } });
        fireEvent.change(screen.getByLabelText("Evidence receipts section title"), { target: { value: "Verified artifacts" } });
        fireEvent.click(screen.getByRole("button", { name: "Move Findings up" }));
        expect(within(screen.getByRole("list", { name: "Report section order" })).getAllByRole("listitem")[0]).toHaveTextContent("1. Findings");
        fireEvent.click(screen.getByRole("button", { name: "Download report" }));
        await screen.findByText(/Campaign report downloaded/);
        expect(JSON.parse(fetchMock.mock.calls[0]![1].body)).toEqual({ format, preset: "full", sections: ["findings", "summary", "reproduction", "evidence"], artifact_mode: "redacted", title: "Отчёт <b>literal</b>", author: "QA team", section_titles: { findings: "Подтверждённые находки", evidence: "Verified artifacts" } });
        expect(downloadBlob).toHaveBeenCalledWith(blob, `ffuuzz-c1.${format === "markdown" ? "md" : format}`);
        expect(document.querySelector("iframe")).toBeNull();
        expect(screen.queryByText("literal", { selector: "b" })).not.toBeInTheDocument();
    });

    it("requires explicit raw consent and forgets it after download, changing modes and reopening", async () => {
        fetchMock.mockResolvedValue({ ok: true, status: 200, blob: async () => new Blob(["private report"]) });
        render(<ReportExport mode="campaign" campaignId="c1" />);
        fireEvent.click(screen.getByRole("button", { name: "Export report" }));
        expect(screen.getByLabelText("Report artifact content")).toHaveValue("none");
        fireEvent.change(screen.getByLabelText("Report artifact content"), { target: { value: "raw" } });
        expect(screen.getByRole("region", { name: "Raw artifact warning" })).toHaveTextContent("bodies, cookies and authorization credentials");
        fireEvent.click(screen.getByRole("button", { name: "Download report" }));
        expect(fetchMock).not.toHaveBeenCalled();
        const consent = screen.getByRole("checkbox", { name: "I understand this raw report includes private traffic and credentials." });
        fireEvent.click(consent); fireEvent.click(screen.getByRole("button", { name: "Download report" }));
        await screen.findByText(/Campaign report downloaded/);
        expect(JSON.parse(fetchMock.mock.calls[0]![1].body).artifact_mode).toBe("raw");
        expect(consent).not.toBeChecked();
        expect(screen.getByRole("button", { name: "Download report" })).toBeDisabled();
        fireEvent.click(consent);
        fireEvent.change(screen.getByLabelText("Report artifact content"), { target: { value: "redacted" } });
        fireEvent.change(screen.getByLabelText("Report artifact content"), { target: { value: "raw" } });
        expect(screen.getByRole("checkbox", { name: /I understand this raw report/ })).not.toBeChecked();
        fireEvent.click(screen.getByRole("button", { name: "Done" })); fireEvent.click(screen.getByRole("button", { name: "Export report" }));
        expect(screen.getByLabelText("Report artifact content")).toHaveValue("none");
        expect(screen.queryByRole("region", { name: "Raw artifact warning" })).not.toBeInTheDocument();
        expect(fetchMock).toHaveBeenCalledTimes(1);
    });

    it.each([["Report title", 200], ["Report author", 200], ["Summary section title", 120]] as const)("checks the UTF-8 byte boundary for %s", (label, limit) => {
        render(<ReportExport mode="campaign" campaignId="c1" />);
        fireEvent.click(screen.getByRole("button", { name: "Export report" }));
        fireEvent.click(screen.getByText("Report headings and author"));
        const input = screen.getByLabelText(label);
        fireEvent.change(input, { target: { value: "я".repeat(limit / 2 + 1) } });
        expect(input).toHaveAttribute("aria-invalid", "true");
        expect(screen.getByRole("alert")).toHaveTextContent(`at most ${limit} UTF-8 bytes`);
        expect(screen.getByRole("button", { name: "Download report" })).toBeDisabled();
        expect(fetchMock).not.toHaveBeenCalled();
        fireEvent.change(input, { target: { value: "я".repeat(limit / 2) } });
        expect(input).toHaveAttribute("aria-invalid", "false");
        expect(screen.getByRole("button", { name: "Download report" })).toBeEnabled();
    });

    it("rejects invisible formatting characters without sending the options", () => {
        render(<ReportExport mode="campaign" campaignId="c1" />);
        fireEvent.click(screen.getByRole("button", { name: "Export report" }));
        fireEvent.change(screen.getByLabelText("Report title"), { target: { value: "Title\u202Ehidden" } });
        expect(screen.getByRole("alert")).toHaveTextContent("invisible formatting characters");
        expect(screen.getByRole("button", { name: "Download report" })).toBeDisabled();
        expect(fetchMock).not.toHaveBeenCalled();
    });

    it("keeps unsupported artifact and title customization out of gRPC exports", async () => {
        fetchMock.mockResolvedValueOnce({ ok: true, status: 200, blob: async () => new Blob(["gRPC report"]) });
        render(<ReportExport mode="campaign" campaignId="g1" protocol="grpc" />);
        fireEvent.click(screen.getByRole("button", { name: "Export report" }));
        expect(screen.queryByLabelText("Report artifact content")).not.toBeInTheDocument();
        expect(screen.queryByLabelText("Report title")).not.toBeInTheDocument();
        expect(screen.queryByText("Report headings and author")).not.toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Download report" }));
        await screen.findByText(/Campaign report downloaded/);
        const [url, request] = fetchMock.mock.calls[0]!;
        expect(url).toBe("/api/v1/grpc/campaigns/g1/report");
        expect(JSON.parse(request.body)).toEqual({ format: "html", preset: "full", sections: ["summary", "findings", "reproduction", "evidence"] });
    });

    it("never downloads a partial artifact report on 413 and retains options for retry", async () => {
        fetchMock.mockResolvedValueOnce({ ok: false, status: 413, json: async () => ({ error: "REPORT_TOO_LARGE", message: "artifact budget exceeded", request_id: "artifact-report-request" }) });
        fetchMock.mockResolvedValueOnce({ ok: true, status: 200, blob: async () => new Blob(["complete report"]) });
        render(<ReportExport mode="campaign" campaignId="c1" />);
        fireEvent.click(screen.getByRole("button", { name: "Export report" }));
        fireEvent.change(screen.getByLabelText("Report artifact content"), { target: { value: "redacted" } });
        fireEvent.change(screen.getByLabelText("Report title"), { target: { value: "Retained title" } });
        fireEvent.click(screen.getByRole("button", { name: "Download report" }));
        expect(await screen.findByRole("alert")).toHaveTextContent("artifact-report-request");
        expect(screen.getByRole("alert")).toHaveTextContent("REPORT_TOO_LARGE");
        expect(downloadBlob).not.toHaveBeenCalled();
        expect(screen.getByLabelText("Report title")).toHaveValue("Retained title");
        expect(screen.getByLabelText("Report artifact content")).toHaveValue("redacted");
        fireEvent.click(screen.getByRole("button", { name: "Download report" }));
        await screen.findByText(/Campaign report downloaded/);
        expect(fetchMock.mock.calls[1]![1].body).toBe(fetchMock.mock.calls[0]![1].body);
        expect(downloadBlob).toHaveBeenCalledTimes(1);
    });

    it("requires a selected section and restores sections when changing template", () => {
        render(<ReportExport mode="campaign" campaignId="c1" />);
        fireEvent.click(screen.getByRole("button", { name: "Export report" }));
        fireEvent.change(screen.getByLabelText("Report template"), { target: { value: "executive" } });
        fireEvent.click(screen.getByLabelText("Report section: Summary"));
        expect(screen.getByRole("button", { name: "Download report" })).toBeDisabled();
        expect(screen.getByRole("alert")).toHaveTextContent("Select at least one");
        fireEvent.change(screen.getByLabelText("Report template"), { target: { value: "full" } });
        expect(screen.getByRole("button", { name: "Download report" })).toBeEnabled();
        expect(fetchMock).not.toHaveBeenCalled();
    });

    it("exports filtered findings in explicit batches without silently losing the next page", async () => {
        fetchMock.mockResolvedValueOnce({ ok: true, status: 200, json: async () => ({ format: "json", mime_type: "application/json", content: '{"findings":[]}', next_offset: 50, partial: true, redacted: true }) });
        fetchMock.mockResolvedValueOnce({ ok: true, status: 200, json: async () => ({ format: "json", mime_type: "application/json", content: '{"findings":[]}', redacted: true }) });
        render(<ReportExport mode="findings" filter={{ campaign_id: "c1", type: "SERVER_ERROR", status: "CONFIRMED" }} />);
        fireEvent.click(screen.getByRole("button", { name: "Export findings" }));
        expect(screen.queryByRole("option", { name: "PDF" })).not.toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Download findings batch" }));
        await screen.findByText(/More matching findings are available at offset 50/);
        fireEvent.click(screen.getByRole("button", { name: "Download next findings batch" }));
        await screen.findByText(/No further matching findings/);
        const urls = fetchMock.mock.calls.map(([url]) => new URL(String(url), "https://example.test"));
        expect(urls.map(url => url.searchParams.get("offset"))).toEqual(["0", "50"]);
        for (const url of urls) {
            expect(url.pathname).toBe("/api/v1/findings/export");
            expect(url.searchParams.get("campaign_id")).toBe("c1");
            expect(url.searchParams.get("status")).toBe("CONFIRMED");
            expect(url.searchParams.get("type")).toBe("SERVER_ERROR");
            expect(url.searchParams.get("limit")).toBe("50");
        }
        expect(screen.getByRole("button", { name: "All batches downloaded" })).toBeDisabled();
        expect(downloadBlob).toHaveBeenCalledTimes(2);
    });

    it("restarts a batched findings export after the access context changes", async () => {
        fetchMock.mockImplementation(async () => Response.json({ format: "json", mime_type: "application/json", content: "[]", next_offset: 50, redacted: true }));
        render(<ReportExport mode="findings" filter={{ campaign_id: "c1" }} />);
        fireEvent.click(screen.getByRole("button", { name: "Export findings" }));
        fireEvent.click(screen.getByRole("button", { name: "Download findings batch" }));
        await screen.findByRole("button", { name: "Download next findings batch" });
        act(() => setAPIToken("replacement-token"));
        fireEvent.click(screen.getByRole("button", { name: "Download findings batch" }));
        await screen.findByRole("button", { name: "Download next findings batch" });
        const offsets = fetchMock.mock.calls.map(([url]) => new URL(String(url), "https://example.test").searchParams.get("offset"));
        expect(offsets).toEqual(["0", "0"]);
    });

    it("labels an incomplete findings export without inventing another page", async () => {
        const content = '{"findings":[],"partial":true}';
        fetchMock.mockResolvedValueOnce({ ok: true, status: 200, json: async () => ({ format: "json", mime_type: "application/json", content, partial: true, redacted: true }) });
        render(<ReportExport mode="findings" filter={{ campaign_id: "c1" }} />);
        fireEvent.click(screen.getByRole("button", { name: "Export findings" }));
        fireEvent.click(screen.getByRole("button", { name: "Download findings batch" }));
        await screen.findByText(/This export is incomplete.*Narrow the filters/);
        expect(screen.getByRole("button", { name: "Export incomplete" })).toBeDisabled();
        expect(screen.queryByRole("button", { name: "Download next findings batch" })).not.toBeInTheDocument();
        expect(screen.queryByRole("button", { name: "All batches downloaded" })).not.toBeInTheDocument();
        expect(screen.queryByText(/No further matching findings/)).not.toBeInTheDocument();
        expect(fetchMock).toHaveBeenCalledTimes(1);
        expect(downloadBlob).toHaveBeenCalledTimes(1);
        const [blob, filename] = vi.mocked(downloadBlob).mock.calls[0]!;
        expect(await blob.text()).toBe(content);
        expect(filename).toBe("ffuuzz-findings-0.json");

        // Choosing another format starts at the first valid page again.
        fireEvent.change(screen.getByLabelText("Report format"), { target: { value: "csv" } });
        expect(screen.getByRole("button", { name: "Download findings batch" })).toBeEnabled();
    });

    it("keeps an explicitly complete findings export complete", async () => {
        fetchMock.mockResolvedValueOnce({ ok: true, status: 200, json: async () => ({ format: "json", mime_type: "application/json", content: "{}", partial: false, redacted: true }) });
        render(<ReportExport mode="findings" filter={{}} />);
        fireEvent.click(screen.getByRole("button", { name: "Export findings" }));
        fireEvent.click(screen.getByRole("button", { name: "Download findings batch" }));
        await screen.findByText(/No further matching findings/);
        expect(screen.getByRole("button", { name: "All batches downloaded" })).toBeDisabled();
        expect(downloadBlob).toHaveBeenCalledTimes(1);
    });

    it.each([{ partial: "true" }, { next_offset: 1_000_001 }])("rejects invalid export metadata %j before download", async metadata => {
        fetchMock.mockResolvedValueOnce({ ok: true, status: 200, json: async () => ({ format: "json", mime_type: "application/json", content: "{}", redacted: true, ...metadata }) });
        render(<ReportExport mode="findings" filter={{}} />);
        fireEvent.click(screen.getByRole("button", { name: "Export findings" }));
        fireEvent.click(screen.getByRole("button", { name: "Download findings batch" }));
        await screen.findByRole("alert");
        expect(downloadBlob).not.toHaveBeenCalled();
        expect(fetchMock).toHaveBeenCalledTimes(1);
    });

    it("shows report API failures and retains selections for retry", async () => {
        fetchMock.mockResolvedValueOnce({ ok: false, status: 413, json: async () => ({ error: "REPORT_TOO_LARGE", message: "report exceeds export limit", request_id: "report-request" }) });
        render(<ReportExport mode="campaign" campaignId="c1" />);
        fireEvent.click(screen.getByRole("button", { name: "Export report" }));
        fireEvent.change(screen.getByLabelText("Report format"), { target: { value: "pdf" } });
        fireEvent.click(screen.getByRole("button", { name: "Download report" }));
        await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent("REPORT_TOO_LARGE"));
        expect(screen.getByRole("alert")).toHaveTextContent("report-request");
        expect(screen.getByLabelText("Report format")).toHaveValue("pdf");
        expect(downloadBlob).not.toHaveBeenCalled();
    });

    it("releases a stale campaign report without letting it finish a new export", async () => {
        let finishOld!: (response: Response) => void;
        let finishNew!: (response: Response) => void;
        fetchMock.mockImplementationOnce(() => new Promise<Response>(resolve => { finishOld = resolve; }));
        fetchMock.mockImplementationOnce(() => new Promise<Response>(resolve => { finishNew = resolve; }));
        render(<ReportExport mode="campaign" campaignId="c1" />);
        fireEvent.click(screen.getByRole("button", { name: "Export report" }));
        fireEvent.change(screen.getByLabelText("Report format"), { target: { value: "pdf" } });
        fireEvent.click(screen.getByRole("button", { name: "Download report" }));
        const oldRequest = fetchMock.mock.calls[0]![1];

        act(() => setAPIToken("new-token"));
        expect(oldRequest.signal.aborted).toBe(true);
        expect(screen.getByRole("alert")).toHaveTextContent("API access changed");
        expect(screen.getByRole("button", { name: "Done" })).toBeEnabled();
        expect(screen.getByLabelText("Report format")).toHaveValue("pdf");
        fireEvent.click(screen.getByRole("button", { name: "Download report" }));
        expect(fetchMock.mock.calls[1]![1].body).toBe(oldRequest.body);

        await act(async () => finishOld(new Response("old report")));
        expect(screen.getByRole("button", { name: "Cancel export" })).toBeEnabled();
        expect(downloadBlob).not.toHaveBeenCalled();
        await act(async () => finishNew(new Response("new report")));
        expect(screen.getByRole("button", { name: "Done" })).toBeEnabled();
        expect(downloadBlob).toHaveBeenCalledTimes(1);
        expect(vi.mocked(downloadBlob).mock.calls[0]![1]).toBe("ffuuzz-c1.pdf");
    });
});

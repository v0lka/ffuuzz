import { beforeEach, afterEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, fireEvent, waitFor } from "@testing-library/react";
import { CURLExportButton } from "@/components/CURLExportButton";
import type { Exchange } from "@/types/api";
import { downloadBlob } from "@/utils/download";
import { setAPIToken } from "@/api/access";

vi.mock("@/utils/download", async () => ({ ...await vi.importActual("@/utils/download"), downloadBlob: vi.fn() }));
const fetchMock = vi.fn();
const writeText = vi.fn();
const command = "curl --url 'https://example.test/<img src=x onerror=alert(1)>'";
const exportResult = { request_id: "request-2", shell: "posix", command, limitations: ["exports one exchange; preceding steps are not executed"], files: [{ name: "ffuuzz-request-body.bin", content_b64: "AAEC/w==" }] };

beforeEach(() => {
    fetchMock.mockReset(); writeText.mockReset().mockResolvedValue(undefined);
    vi.mocked(downloadBlob).mockClear();
    vi.stubGlobal("fetch", fetchMock);
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
});
afterEach(() => { setAPIToken(""); vi.unstubAllGlobals(); });

describe("cURL export", () => {
    it("releases the button on access change while the old response is still pending", async () => {
        let finishOld!: (response: Response) => void;
        let finishNew!: (response: Response) => void;
        fetchMock.mockImplementationOnce(() => new Promise<Response>(resolve => { finishOld = resolve; }))
            .mockImplementationOnce(() => new Promise<Response>(resolve => { finishNew = resolve; }));
        render(<CURLExportButton kind="finding" id="f1" />);
        fireEvent.click(screen.getByRole("button", { name: "Copy cURL" }));
        const oldSignal = fetchMock.mock.calls[0]![1].signal as AbortSignal;
        act(() => { setAPIToken("replacement"); });
        expect(oldSignal.aborted).toBe(true);
        fireEvent.click(screen.getByRole("button", { name: "Copy cURL" }));
        await act(async () => { finishOld(new Response(JSON.stringify({ ...exportResult, command: "curl old" }))); });
        expect(screen.getByRole("button", { name: "Preparing cURL…" })).toBeDisabled();
        expect(writeText).not.toHaveBeenCalled();
        await act(async () => { finishNew(new Response(JSON.stringify(exportResult))); });
        expect(writeText).toHaveBeenCalledExactlyOnceWith(command);
    });
    it("respects the server's global index bound even on the final allowed page", async () => {
        const entries = [0, 1].map(index => ({ request_id: `request-${index}`, request: { method: "POST", path: `/path-${index}` } })) as Exchange[];
        fetchMock.mockResolvedValueOnce(new Response(JSON.stringify(exportResult)));
        render(<CURLExportButton kind="recording" id="r1" entries={entries} entryOffset={1_000_000} />);
        fireEvent.change(screen.getByLabelText("cURL request"), { target: { value: "1" } });
        expect(screen.getByRole("button", { name: "Copy cURL" })).toBeDisabled();
        expect(screen.getByText(/exceeds the cURL export limit/)).toBeInTheDocument();
        expect(fetchMock).not.toHaveBeenCalled();
        fireEvent.change(screen.getByLabelText("cURL request"), { target: { value: "0" } });
        fireEvent.click(screen.getByRole("button", { name: "Copy cURL" }));
        await screen.findByText("cURL copied to clipboard.");
        expect(fetchMock.mock.calls[0]![0]).toContain("exchange_index=1000000");
    });

    it("exports a single request from a later page using its original index", async () => {
        fetchMock.mockResolvedValueOnce(new Response(JSON.stringify(exportResult)));
        const entries = [{ request_id: "request-40", request: { method: "POST", path: "/path-40" } }] as Exchange[];
        render(<CURLExportButton kind="recording" id="r1" entries={entries} entryOffset={40} />);
        expect(screen.queryByLabelText("cURL request")).not.toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Copy cURL" }));
        await screen.findByText("cURL copied to clipboard.");
        expect(fetchMock.mock.calls[0]![0]).toBe("/api/v1/recordings/r1/curl?exchange_index=40");
        expect(fetchMock.mock.calls[0]![1].signal).toBeInstanceOf(AbortSignal);
    });

    it("cancels an export when its page leaves and ignores a late reply before copying", async () => {
        let finish!: (value: Response) => void;
        fetchMock.mockImplementation(() => new Promise<Response>(resolve => { finish = resolve; }));
        const entries = [{ request_id: "request-20", request: { method: "POST", path: "/path-20" } }] as Exchange[];
        const view = render(<CURLExportButton kind="recording" id="r1" entries={entries} entryOffset={20} />);
        fireEvent.click(screen.getByRole("button", { name: "Copy cURL" }));
        await waitFor(() => expect(fetchMock).toHaveBeenCalledOnce());
        const signal = fetchMock.mock.calls[0]![1].signal as AbortSignal;
        view.unmount(); expect(signal.aborted).toBe(true);
        await act(async () => { finish(new Response(JSON.stringify(exportResult))); });
        expect(writeText).not.toHaveBeenCalled();
    });

    it("selects any entry in a large session without mounting an unbounded options list", async () => {
        fetchMock.mockResolvedValueOnce({ ok: true, status: 200, json: async () => exportResult });
        const entries = Array.from({ length: 2200 }, (_, index) => ({ request_id: `r${index}`, request: { method: "GET", path: `/path-${index}` } })) as Exchange[];
        render(<CURLExportButton kind="recording" id="r1" entries={entries} />);
        expect(screen.queryAllByRole("option")).toHaveLength(0);
        fireEvent.change(screen.getByLabelText("cURL request number"), { target: { value: "2201" } });
        expect(screen.getByRole("button", { name: "Copy cURL" })).toBeDisabled();
        fireEvent.change(screen.getByLabelText("cURL request number"), { target: { value: "2200" } });
        expect(screen.getByText(/path-2199/)).toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Copy cURL" }));
        await screen.findByText("cURL copied to clipboard.");
        expect(fetchMock.mock.calls[0]![0]).toBe("/api/v1/recordings/r1/curl?exchange_index=2199");
    });
    it("copies a finding command as plain text and downloads body bytes separately", async () => {
        fetchMock.mockResolvedValueOnce({ ok: true, status: 200, json: async () => exportResult });
        render(<CURLExportButton kind="finding" id="f1" />);
        fireEvent.click(screen.getByRole("button", { name: "Copy cURL" }));
        await screen.findByText("cURL copied to clipboard.");
        expect(fetchMock.mock.calls[0]![0]).toBe("/api/v1/findings/f1/curl");
        expect(writeText).toHaveBeenCalledWith(command);
        expect(screen.getByLabelText("cURL command")).toHaveValue(command);
        expect(document.querySelector("img")).toBeNull();
        expect(screen.getByRole("list", { name: "cURL limitations" })).toHaveTextContent("preceding steps are not executed");
        fireEvent.click(screen.getByRole("button", { name: "Download request body" }));
        const [blob, name] = vi.mocked(downloadBlob).mock.calls[0]!;
        expect(name).toBe("ffuuzz-request-body.bin");
        const reader = new FileReader();
        const bytes = new Promise(resolve => { reader.onload = () => resolve(Array.from(new Uint8Array(reader.result as ArrayBuffer))); });
        reader.readAsArrayBuffer(blob);
        await expect(bytes).resolves.toEqual([0, 1, 2, 255]);
    });

    it("selects an original recording exchange and retains manual copy after clipboard rejection", async () => {
        writeText.mockRejectedValue(new Error("denied"));
        fetchMock.mockResolvedValueOnce({ ok: true, status: 200, json: async () => exportResult });
        const entries = [0, 1].map(index => ({ request_id: `r${index}`, request: { method: "POST", path: `/path-${index}` } })) as Exchange[];
        render(<CURLExportButton kind="recording" id="r1" entries={entries} />);
        fireEvent.change(screen.getByLabelText("cURL request"), { target: { value: "1" } });
        fireEvent.click(screen.getByRole("button", { name: "Copy cURL" }));
        await screen.findByText(/Could not access the clipboard/);
        expect(fetchMock.mock.calls[0]![0]).toBe("/api/v1/recordings/r1/curl?exchange_index=1");
        expect(screen.getByLabelText("cURL command")).toHaveValue(command);
        writeText.mockResolvedValue(undefined);
        fireEvent.click(screen.getByRole("button", { name: "Copy command" }));
        await screen.findByText("cURL copied to clipboard.");
        expect(fetchMock).toHaveBeenCalledOnce();
    });

    it.each([
        [404, "NOT_FOUND", "artifact not found for this finding"],
        [422, "ARTIFACT_UNAVAILABLE", "artifact has not been published"],
        [422, "CURL_UNSUPPORTED", "request body is truncated"],
    ])("shows export failure %s/%s without a command", async (status, error, message) => {
        fetchMock.mockResolvedValueOnce({ ok: false, status, json: async () => ({ error, message, request_id: "curl-request" }) });
        render(<CURLExportButton kind="finding" id="f1" />);
        fireEvent.click(screen.getByRole("button", { name: "Copy cURL" }));
        await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent(String(message)));
        expect(screen.getByRole("alert")).toHaveTextContent("curl-request");
        expect(screen.queryByLabelText("cURL command")).not.toBeInTheDocument();
        expect(writeText).not.toHaveBeenCalled();
    });
});

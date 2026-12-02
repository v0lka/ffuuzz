import { beforeEach, afterEach, describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@/test/test-utils";
import { FindingAnalyses } from "@/components/FindingAnalyses";
import { FindingAnalysisInput } from "@/components/FindingAnalysisInput";
import { attemptFixture } from "@/test/assessment-fixtures";
import { downloadBlob } from "@/utils/download";

vi.mock("@/utils/download", () => ({ downloadBlob: vi.fn() }));
const fetcher = vi.fn();
const input = String.raw`{ "schema_version":2,"finding_id":"finding-1", "marker":"\u003cscript\u003ealert(1)\u003c/script\u003e", "observed_bytes":9007199254740993 }`;
const source = `${JSON.stringify(attemptFixture).slice(0, -1)},"input":${input}}`;
const response = (text = source, status = 200) => ({ status, ok: status < 400, text: async () => text, json: async () => JSON.parse(text) });
const readBlob = (blob: Blob) => new Promise<string>((resolve, reject) => { const reader = new FileReader(); reader.onload = () => resolve(String(reader.result)); reader.onerror = reject; reader.readAsText(blob); });
const show = (attempt = attemptFixture) => render(<FindingAnalysisInput findingId="finding-1" attempt={attempt} />, { initialEntries: ["/ui"] });

beforeEach(() => { fetcher.mockReset().mockResolvedValue(response()); vi.mocked(downloadBlob).mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => vi.unstubAllGlobals());

describe("Explicit saved analysis input", () => {
    it("keeps history reads separate from input loading and does not load snapshots on history refresh", async () => {
        fetcher.mockResolvedValue({ status: 200, ok: true, json: async () => [attemptFixture] });
        render(<FindingAnalyses findingId="finding-1" />, { initialEntries: ["/ui"] });
        fireEvent.click(screen.getByRole("button", { name: "Load analysis history" })); await screen.findByRole("button", { name: "View saved input" });
        fireEvent.click(screen.getByRole("button", { name: "Refresh analysis history" })); await waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
        expect(fetcher.mock.calls.every(([url, init]) => String(url).endsWith("/analyses?limit=20&offset=0") && init.method === "GET")).toBe(true); expect(downloadBlob).not.toHaveBeenCalled();
    });
    it("shows loading, renders evidence as text and downloads the exact received input JSON", async () => {
        let resolve!: (value: ReturnType<typeof response>) => void;
        fetcher.mockImplementationOnce(() => new Promise<ReturnType<typeof response>>(done => { resolve = done; }));
        show(); expect(fetcher).not.toHaveBeenCalled(); fireEvent.click(screen.getByRole("button", { name: "View saved input" }));
        expect(screen.getByRole("status")).toHaveTextContent("Loading saved analysis input"); expect(screen.getByRole("button", { name: "Download saved input (JSON)" })).toBeDisabled();
        resolve(response()); await waitFor(() => expect(screen.getByRole("button", { name: "Download saved input (JSON)" })).toBeEnabled());
        expect(screen.getByText(/alert\(1\)/)).toBeInTheDocument(); expect(document.querySelector("script")).toBeNull();
        fireEvent.click(screen.getByRole("button", { name: "Download saved input (JSON)" }));
        const [blob, name] = vi.mocked(downloadBlob).mock.calls[0]!; expect(await readBlob(blob)).toBe(input); expect(name).toBe("ffuuzz-analysis-input-attempt-1.json");
        fireEvent.click(screen.getByRole("button", { name: "Hide saved input" })); expect(screen.queryByRole("button", { name: "Download saved input (JSON)" })).not.toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "View saved input" })); await screen.findByRole("button", { name: "Download saved input (JSON)" });
        expect(fetcher).toHaveBeenCalledTimes(1); expect(fetcher.mock.calls[0]?.[1]?.method).toBe("GET"); expect(localStorage.length).toBe(0); expect(sessionStorage.length).toBe(0);
    });
    it("reports API failures with request ID and only retries the read through an explicit action", async () => {
        fetcher.mockResolvedValueOnce(response(JSON.stringify({ error: "NOT_FOUND", message: "Analysis not found", request_id: "input-read-error" }), 404));
        show(); fireEvent.click(screen.getByRole("button", { name: "View saved input" })); expect(await screen.findByRole("alert")).toHaveTextContent("input-read-error");
        expect(screen.getByRole("button", { name: "Download saved input (JSON)" })).toBeDisabled(); expect(downloadBlob).not.toHaveBeenCalled(); expect(fetcher).toHaveBeenCalledTimes(1);
        fireEvent.click(screen.getByRole("button", { name: "Reload saved input" })); await waitFor(() => expect(screen.getByRole("button", { name: "Download saved input (JSON)" })).toBeEnabled()); expect(fetcher).toHaveBeenCalledTimes(2); expect(fetcher.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
    it("leaves legacy attempts unavailable without requesting or inventing a snapshot", () => {
        show({ ...attemptFixture, evidence_schema_version: 0, input_sha256: "", prompt_version: "legacy/unknown" });
        expect(screen.getByRole("button", { name: "View saved input" })).toBeDisabled(); expect(screen.getByText(/No reproducible input snapshot/)).toBeInTheDocument(); expect(fetcher).not.toHaveBeenCalled();
    });
    it("reports a browser download error without making another API or model request", async () => {
        vi.mocked(downloadBlob).mockImplementationOnce(() => { throw new Error("Download blocked"); });
        show(); fireEvent.click(screen.getByRole("button", { name: "View saved input" })); await waitFor(() => expect(screen.getByRole("button", { name: "Download saved input (JSON)" })).toBeEnabled());
        fireEvent.click(screen.getByRole("button", { name: "Download saved input (JSON)" })); expect(screen.getByRole("alert")).toHaveTextContent("Download blocked"); expect(fetcher).toHaveBeenCalledTimes(1);
    });
    it("does not export stale data after an explicit refresh fails", async () => {
        show(); fireEvent.click(screen.getByRole("button", { name: "View saved input" })); await waitFor(() => expect(screen.getByRole("button", { name: "Download saved input (JSON)" })).toBeEnabled());
        fetcher.mockResolvedValueOnce(response(JSON.stringify({ error: "UNAVAILABLE", message: "History unavailable", request_id: "input-refresh-error" }), 503));
        fireEvent.click(screen.getByRole("button", { name: "Reload saved input" })); expect(await screen.findByRole("alert")).toHaveTextContent("input-refresh-error"); expect(screen.getByRole("button", { name: "Download saved input (JSON)" })).toBeDisabled(); expect(downloadBlob).not.toHaveBeenCalled();
    });
});

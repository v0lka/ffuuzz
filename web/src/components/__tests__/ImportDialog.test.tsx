import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { render, screen, fireEvent, waitFor, act, within } from "@/test/test-utils";
import { ImportDialog } from "@/components/ImportDialog";
import { MAX_IMPORT_BYTES } from "@/utils/imports";

const fetchMock = vi.fn();
const result = { imported: 1, skipped: 0, failed: 0, total: 1, session_ids: ["new-recording"], skipped_session_ids: null, filtered: 2, source_entries: 3, source_version: "1.2" };
const session = { schema_version: 1, id: "s-1", target: { scheme: "https", host: "example.com", port: 443, path: "/" }, created_at: "2026-10-16T00:00:00Z" };

function show(onClose = vi.fn()) {
    render(<ImportDialog open onClose={onClose} />, { initialEntries: ["/ui"] });
    return onClose;
}
async function choose(contents: string, name = "capture.json") {
    const input = screen.getByLabelText("HAR, OpenAPI / Swagger, or FFUUZZ file");
    fireEvent.change(input, { target: { files: [new File([contents], name)] } });
    await waitFor(() => expect(screen.queryByText("Reading file…")).not.toBeInTheDocument());
}
function respond(data: unknown, status = 201) {
    return { ok: status < 400, status, json: async () => data };
}

beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
});
afterEach(() => { vi.unstubAllGlobals(); });

describe("ImportDialog", () => {
    it("mounts only when opened", () => {
        const { container } = render(<ImportDialog open={false} onClose={vi.fn()} />, { initialEntries: ["/ui"] });
        expect(container).toBeEmptyDOMElement();
    });

    it("keeps the complete HAR result visible and sends multipart options", async () => {
        fetchMock.mockResolvedValueOnce(respond(result));
        const onClose = show();
        await choose(JSON.stringify({ log: { version: "1.2", entries: [{}, {}, {}] } }));
        expect(screen.getByText(/Imported as independent examples/)).toBeInTheDocument();
        fireEvent.change(screen.getByLabelText("Exclude patterns"), { target: { value: "*/health\n*/analytics/*" } });
        fireEvent.click(screen.getByRole("button", { name: "Import" }));
        await screen.findByText("Import complete");
        const [url, options] = fetchMock.mock.calls[0]!;
        expect(url).toBe("/api/v1/recordings/import/har");
        expect(options.body).toBeInstanceOf(FormData);
        expect(options.body.get("exclude_patterns")).toBe("*/health\n*/analytics/*");
        expect(options.body.get("file").name).toBe("capture.json");
        expect(options.headers?.["Content-Type"]).toBeUndefined();
        expect(screen.getByText("Imported sessions")).toBeInTheDocument();
        expect(screen.getByText("Filtered requests")).toBeInTheDocument();
        expect(onClose).not.toHaveBeenCalled();
        expect(screen.queryByRole("button", { name: "Import" })).not.toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Done" }));
        expect(onClose).toHaveBeenCalledOnce();
    });

    it.each(["openapi: '3.1.0'\ninfo: {}", '{"swagger":"2.0","info":{}}'])("uploads OpenAPI YAML and Swagger JSON with the override", async contents => {
        fetchMock.mockResolvedValueOnce(respond({ ...result, source_version: "3.1.0" }));
        show();
        await choose(contents, "api.yaml");
        expect(screen.getByText(/Imported as independent request examples/)).toBeInTheDocument();
        fireEvent.change(screen.getByLabelText("Base URL override"), { target: { value: "https://target.example/v1" } });
        fireEvent.click(screen.getByRole("button", { name: "Import" }));
        await screen.findByText("Import complete");
        const [url, options] = fetchMock.mock.calls[0]!;
        expect(url).toBe("/api/v1/recordings/import/openapi");
        expect(options.body.get("base_url")).toBe("https://target.example/v1");
    });

    it.each([
        { contents: '{"log":{"version":"1.2","entries":[{},{},{}]}}', version: "1.2" },
        { contents: "openapi: '3.1.0'\ninfo: {}", version: "3.1.0" },
    ])("shows partial failure details for $version and requires an explicit new import", async ({ contents, version }) => {
        fetchMock.mockResolvedValueOnce(respond({ ...result, imported: 1, skipped: 2, failed: 3, total: 6, filtered: 4, source_entries: 10, source_version: version, errors: ["session at index 1: import failed"] }));
        show();
        await choose(contents);
        fireEvent.click(screen.getByRole("button", { name: "Import" }));
        await screen.findByText("Import finished with errors");
        for (const [label, value] of [["Imported sessions", "1"], ["Skipped sessions", "2"], ["Failed sessions", "3"], ["Filtered requests", "4"]]) {
            expect(within(screen.getByText(label!).parentElement!).getByText(value!)).toBeInTheDocument();
        }
        expect(screen.getByText(`Sessions processed: 6. Source / generated requests: 10. Source version: ${version}.`)).toBeInTheDocument();
        expect(screen.getByText("session at index 1: import failed")).toBeInTheDocument();
        expect(screen.getByText(/Skipped sessions were already present/)).toBeInTheDocument();
        expect(fetchMock).toHaveBeenCalledOnce();
        fireEvent.click(screen.getByRole("button", { name: "Import another file" }));
        expect(screen.getByRole("button", { name: "Import" })).toBeDisabled();
        expect(screen.queryByText("Import finished with errors")).not.toBeInTheDocument();
    });

    it("preserves the selected file and request ID after a server error", async () => {
        fetchMock.mockResolvedValueOnce(respond({ error: "INVALID_OPENAPI", message: "could not generate OpenAPI seeds", request_id: "request-123" }, 400));
        show();
        await choose('{"openapi":"3.0.3"}');
        fireEvent.click(screen.getByRole("button", { name: "Import" }));
        await screen.findByText("could not generate OpenAPI seeds");
        expect(screen.getByText("Request ID: request-123")).toBeInTheDocument();
        expect(screen.getByRole("button", { name: "Import" })).toBeEnabled();
        expect(screen.getByLabelText("Base URL override")).toBeInTheDocument();
    });

    it("blocks closing, editing and duplicate submission during upload", async () => {
        let complete!: (value: unknown) => void;
        fetchMock.mockReturnValueOnce(new Promise(resolve => { complete = resolve; }));
        const onClose = show();
        await choose(JSON.stringify([session]));
        const submit = screen.getByRole("button", { name: "Import" });
        fireEvent.click(submit);
        fireEvent.click(submit);
        await waitFor(() => expect(fetchMock).toHaveBeenCalledOnce());
        expect(screen.getByRole("button", { name: "Cancel" })).toBeDisabled();
        expect(screen.getByLabelText("HAR, OpenAPI / Swagger, or FFUUZZ file")).toBeDisabled();
        fireEvent(screen.getByRole("dialog"), new Event("cancel", { cancelable: true }));
        expect(onClose).not.toHaveBeenCalled();
        await act(async () => { complete(respond(result)); });
        await screen.findByText("Import complete");
    });

    it("rejects invalid files, excessive patterns and invalid base URLs before upload", async () => {
        show();
        const oversized = new File(["x"], "large.har");
        Object.defineProperty(oversized, "size", { value: MAX_IMPORT_BYTES + 1 });
        fireEvent.change(screen.getByLabelText("HAR, OpenAPI / Swagger, or FFUUZZ file"), { target: { files: [oversized] } });
        expect(screen.getByText(/exceeds the 10 MiB/)).toBeInTheDocument();
        await choose('{"log":{"entries":[]}}');
        fireEvent.change(screen.getByLabelText("Exclude patterns"), { target: { value: Array(65).fill("*").join("\n") } });
        expect(screen.getByRole("button", { name: "Import" })).toBeDisabled();
        await choose('{"openapi":"3.0.3"}');
        fireEvent.change(screen.getByLabelText("Base URL override"), { target: { value: "file:///private/data" } });
        expect(screen.getByRole("button", { name: "Import" })).toBeDisabled();
        expect(fetchMock).not.toHaveBeenCalled();
    });

    it("uploads native sessions through the JSON route", async () => {
        fetchMock.mockResolvedValueOnce(respond({ ...result, filtered: undefined }));
        show();
        await choose(JSON.stringify({ sessions: [session] }));
        expect(screen.getByText(/JSON sessions without a kind keep the existing scenario behavior/)).toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Import" }));
        await screen.findByText("Import complete");
        const [url, options] = fetchMock.mock.calls[0]!;
        expect(url).toBe("/api/v1/recordings/import");
        expect(JSON.parse(options.body)).toEqual({ sessions: [session] });
    });
});

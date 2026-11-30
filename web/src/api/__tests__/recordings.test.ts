import { describe, it, expect, vi, beforeEach } from "vitest";
import { ApiClientError } from "@/api/client";
import { listRecordings, exportRecordings, importHAR, importOpenAPI } from "@/api/recordings";
import { MAX_IMPORT_BYTES } from "@/utils/imports";

// Mock global fetch
const mockFetch = vi.fn();
globalThis.fetch = mockFetch;

beforeEach(() => {
    mockFetch.mockReset();
});

describe("multipart imports", () => {
    const partialResult = {
        imported: 1, skipped: 1, failed: 1, total: 3,
        session_ids: ["imported-session"], skipped_session_ids: ["existing-session"],
        errors: ["session at index 2: import failed"],
        filtered: 2, source_entries: 5, source_version: "3.1.0",
    };
    const harOptions = [...Array<string>(7).fill("a".repeat(2047)), "b".repeat(2048)].join("\n");
    const basePrefix = "https://api.example/";
    const openapiOptions = basePrefix + "a".repeat(16 * 1024 - basePrefix.length);
    const importers = [
        { name: "HAR", upload: importHAR, route: "har", option: "exclude_patterns", value: harOptions },
        { name: "OpenAPI", upload: importOpenAPI, route: "openapi", option: "base_url", value: openapiOptions },
    ];

    it.each(importers)("$name accepts a 10 MiB file plus 16 KiB options and retains the partial result", async ({ upload, route, option, value }) => {
        const file = new File([new Uint8Array(10_485_760)], "import.json");
        expect(file.size).toBe(MAX_IMPORT_BYTES);
        expect(new TextEncoder().encode(value)).toHaveLength(16_384);
        mockFetch.mockResolvedValueOnce({ status: 201, ok: true, json: async () => partialResult });

        await expect(upload(file, value)).resolves.toEqual(partialResult);

        expect(mockFetch).toHaveBeenCalledOnce();
        const [url, request] = mockFetch.mock.calls[0]!;
        expect(url).toBe(`/api/v1/recordings/import/${route}`);
        expect(request.body).toBeInstanceOf(FormData);
        expect(request.body.get("file").size).toBe(10_485_760);
        expect(request.body.get(option)).toBe(value);
        expect(request.headers["Content-Type"]).toBeUndefined();
    });

    it.each(importers)("$name rejects an empty file, a file one byte over the limit, and options one byte over the limit", async ({ upload, route, value }) => {
        await expect(upload(new File([], "empty.json"))).rejects.toThrow("nonempty");
        await expect(upload(new File([new Uint8Array(10_485_761)], "large.json"))).rejects.toThrow("10 MiB");
        const oversizedOptions = route === "har" ? "a" + value : value + "a";
        await expect(upload(new File(["{}"], "small.json"), oversizedOptions)).rejects.toThrow("16 KiB");
        expect(mockFetch).not.toHaveBeenCalled();
    });

    it("sends the trimmed HAR patterns that were validated, including a 2 KiB UTF-8 pattern", async () => {
        mockFetch.mockResolvedValueOnce({ status: 201, ok: true, json: async () => partialResult });
        const pattern = "я".repeat(1024);
        await importHAR(new File(["{}"], "capture.har"), `  ${pattern}, \n /health  , \t \n `);
        expect(mockFetch.mock.calls[0]![1].body.get("exclude_patterns")).toBe(`${pattern}\n/health`);
    });

    it("sends the trimmed OpenAPI base URL that was validated", async () => {
        mockFetch.mockResolvedValueOnce({ status: 201, ok: true, json: async () => partialResult });
        await importOpenAPI(new File(["{}"], "api.json"), " \t https://api.example/v1 \n ");
        expect(mockFetch.mock.calls[0]![1].body.get("base_url")).toBe("https://api.example/v1");
    });
});

// ── listRecordings ────────────────────────────────────────────

describe("listRecordings", () => {
    it.each([["http", 80], ["https", 443], ["http", 8080]] as const)("retains the complete %s:%i origin in the request", async (scheme, port) => {
        mockFetch.mockResolvedValueOnce({ status: 200, ok: true, json: async () => [] });
        await listRecordings({ scheme, host: "example.test", port, path_prefix: "/api" });
        const url = new URL(mockFetch.mock.calls[0]![0], "https://local.test");
        expect(Object.fromEntries(url.searchParams)).toEqual({ scheme, host: "example.test", port: String(port), path_prefix: "/api" });
    });
    it("returns empty array when response is null", async () => {
        mockFetch.mockResolvedValueOnce({
            status: 200,
            ok: true,
            json: () => Promise.resolve(null),
        });

        const result = await listRecordings();
        expect(result).toEqual([]);
    });

    it("passes params to fetch URL", async () => {
        mockFetch.mockResolvedValueOnce({
            status: 200,
            ok: true,
            json: () => Promise.resolve([]),
        });

        await listRecordings({ host: "example.com", path_prefix: "/api/v1" });

        const calls = mockFetch.mock.calls;
        expect(calls).toHaveLength(1);
        const url = calls[0]![0];
        expect(url).toContain("/api/v1/recordings?");
        expect(url).toContain("host=example.com");
        expect(url).toContain("path_prefix=");
    });
});

// ── exportRecordings ──────────────────────────────────────────

describe("exportRecordings", () => {
    it.each([["http", 80], ["https", 443], ["http", 8080]] as const)("exports the complete %s:%i origin", async (scheme, port) => {
        mockFetch.mockResolvedValueOnce({ status: 200, ok: true, blob: async () => new Blob(["{}"], { type: "application/json" }) });
        await exportRecordings({ scheme, host: "example.test", port, path_prefix: "/api" });
        const url = new URL(mockFetch.mock.calls[0]![0], "https://local.test");
        expect(Object.fromEntries(url.searchParams)).toEqual({ scheme, host: "example.test", port: String(port), path_prefix: "/api" });
    });
    it("creates a download link and calls fetch with correct URL", async () => {
        mockFetch.mockResolvedValueOnce({
            status: 200,
            ok: true,
            blob: () =>
                Promise.resolve(
                    new Blob(["test"], { type: "application/json" }),
                ),
        });

        await exportRecordings();

        expect(mockFetch).toHaveBeenCalledWith("/api/v1/recordings/export", expect.objectContaining({ headers: {} }));
    });

    it("throws ApiClientError on non-ok response", async () => {
        mockFetch.mockResolvedValueOnce({
            status: 500,
            ok: false,
            statusText: "Internal Server Error",
            json: () =>
                Promise.resolve({
                    error: "EXPORT_FAILED",
                    message: "Export failed",
                    request_id: "req-1",
                }),
        });

        const err = await exportRecordings().catch((e) => e);
        expect(err).toBeInstanceOf(ApiClientError);
        expect(err.status).toBe(500);
        expect(err.code).toBe("EXPORT_FAILED");
        expect(err.message).toBe("Export failed");
    });

    it("handles export with params in URL", async () => {
        mockFetch.mockResolvedValueOnce({
            status: 200,
            ok: true,
            blob: () =>
                Promise.resolve(
                    new Blob(["test"], { type: "application/json" }),
                ),
        });

        await exportRecordings({
            host: "example.com",
            path_prefix: "/api/v1",
        });

        const calls = mockFetch.mock.calls;
        expect(calls).toHaveLength(1);
        const url = calls[0]![0] as string;
        expect(url).toContain("/api/v1/recordings/export?");
        expect(url).toContain("host=example.com");
    });
});

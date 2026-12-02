import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { getAPIToken, setAPIToken } from "@/api/access";
import { get } from "@/api/client";
import { importHAR } from "@/api/recordings";
import { openEventStream } from "@/api/eventStream";
import { waitFor } from "@testing-library/react";

beforeEach(() => setAPIToken(""));
afterEach(() => { setAPIToken(""); vi.unstubAllGlobals(); });
describe("API access", () => {
    it("authorizes JSON requests and multipart without forcing a Content-Type", async () => {
        const fetcher = vi.fn().mockResolvedValue({ ok: true, status: 200, json: async () => ({ imported: 0, skipped: 0, failed: 0, total: 0, session_ids: null, skipped_session_ids: null }) });
        vi.stubGlobal("fetch", fetcher);
        setAPIToken(" token-value ");
        await get("/api/v1/config");
        await importHAR(new File(['{"log":{"entries":[]}}'], "requests.har"));
        expect(getAPIToken()).toBe("token-value");
        for (const [, init] of fetcher.mock.calls) {
            expect(new Headers(init.headers).get("Authorization")).toBe("Bearer token-value");
        }
        expect(new Headers(fetcher.mock.calls[1]![1].headers).has("Content-Type")).toBe(false);
        expect(localStorage.length).toBe(0);
    });
    it("parses chunked authenticated SSE, handles done, and cancels the request", async () => {
        const encoder = new TextEncoder();
        let controller: ReadableStreamDefaultController<Uint8Array>;
        const body = new ReadableStream<Uint8Array>({ start(value) { controller = value; } });
        const fetcher = vi.fn().mockResolvedValue({ ok: true, status: 200, body });
        vi.stubGlobal("fetch", fetcher);
        setAPIToken("secret");
        const stream = openEventStream("/api/v1/campaigns/c1/stream");
        const message = vi.fn(); const done = vi.fn(() => stream.close());
        stream.onmessage = message; stream.addEventListener("done", done);
        controller!.enqueue(encoder.encode(': heartbeat\r\ndata: {"campaign_'));
        controller!.enqueue(encoder.encode('id":"c1"}\r\n\r\nevent: done\ndata: {"status":"FINISHED"}\n\n'));
        await waitFor(() => expect(done).toHaveBeenCalledOnce());
        expect(message.mock.calls[0]![0].data).toBe('{"campaign_id":"c1"}');
        expect(fetcher.mock.calls[0]![0]).not.toContain("secret");
        expect(new Headers(fetcher.mock.calls[0]![1].headers).get("Authorization")).toBe("Bearer secret");
        expect(fetcher.mock.calls[0]![1].signal.aborted).toBe(true);
    });

    it("accepts bounded chart snapshots larger than 512 KiB after Go JSON HTML escaping", async () => {
        let controller: ReadableStreamDefaultController<Uint8Array>;
        const body = new ReadableStream<Uint8Array>({ start(value) { controller = value; } });
        vi.stubGlobal("fetch", vi.fn().mockResolvedValue({ ok: true, status: 200, body })); setAPIToken("secret");
        const stream = openEventStream("/api/v1/campaigns/c1/stream"); const message = vi.fn(); stream.onmessage = message;
        const snapshot = JSON.stringify({ campaign_id: "c1", execution: { visualization: { endpoints: Array.from({ length: 256 }, () => ({ method: "GET", path: "/" + "&".repeat(511), requests_sent: 1 })), points: Array.from({ length: 240 }, () => ({ at: "2026-10-16T10:00:00Z", interval_seconds: 1, tests_total: 1, findings_total: 0, requests_sent: 1, tests_per_sec: 1, findings_per_sec: 0 })) } } }).replace(/&/g, "\\u0026");
        expect(snapshot.length).toBeGreaterThan(512 * 1024);
        expect(snapshot.length).toBeLessThan(1024 * 1024);
        controller!.enqueue(new TextEncoder().encode(`data: ${snapshot}\n\n`));
        await waitFor(() => expect(message).toHaveBeenCalledOnce()); stream.close();
    });

    it("rejects an oversized authenticated stream event", async () => {
        let controller: ReadableStreamDefaultController<Uint8Array>;
        const body = new ReadableStream<Uint8Array>({ start(value) { controller = value; } });
        vi.stubGlobal("fetch", vi.fn().mockResolvedValue({ ok: true, status: 200, body })); setAPIToken("secret");
        const stream = openEventStream("/api/v1/campaigns/c1/stream"); const message = vi.fn(), error = vi.fn(); stream.onmessage = message; stream.onerror = error;
        controller!.enqueue(new TextEncoder().encode(`data: ${"x".repeat(1024 * 1024)}\n\n`));
        await waitFor(() => expect(error).toHaveBeenCalledOnce()); expect(message).not.toHaveBeenCalled(); stream.close();
    });
});

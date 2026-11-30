import { afterEach, describe, expect, it, vi } from "vitest";
import { waitFor } from "@testing-library/react";
import { setAPIToken } from "@/api/access";
import { openEventStream } from "@/api/eventStream";

const limit = 1024 * 1024;
const encoder = new TextEncoder();
const doneFrame = 'event: done\ndata: {"status":"FINISHED"}\n\n';

afterEach(() => { setAPIToken(""); vi.unstubAllGlobals(); });

// Exercise the authenticated parser with exactly controlled transport boundaries.
function openChunks(chunks: Uint8Array[]) {
    const body = new ReadableStream<Uint8Array>({ start(controller) {
        for (const chunk of chunks) controller.enqueue(chunk);
        controller.close();
    } });
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue({ ok: true, status: 200, body }));
    setAPIToken("test-token");
    const stream = openEventStream("/api/v1/campaigns/c1/stream");
    const message = vi.fn(), error = vi.fn(), done = vi.fn(() => stream.close());
    stream.onmessage = message; stream.onerror = error; stream.addEventListener("done", done);
    return { stream, message, error, done };
}

describe("authenticated SSE boundaries", () => {
    it.each(["combined", "events", "blocks"])("delivers large events and done in %s chunks", async (mode) => {
        const frame = `data: ${"x".repeat(600 * 1024)}\n\n`;
        const bytes = encoder.encode(frame + frame + doneFrame);
        const chunks = mode === "combined" ? [bytes] : mode === "events"
            ? [encoder.encode(frame), encoder.encode(frame), encoder.encode(doneFrame)]
            : Array.from({ length: Math.ceil(bytes.length / 65536) }, (_, i) => bytes.slice(i * 65536, (i + 1) * 65536));
        const { message, error, done } = openChunks(chunks);
        await waitFor(() => expect(done).toHaveBeenCalledOnce());
        expect(message).toHaveBeenCalledTimes(2);
        expect(message.mock.calls.map(([event]) => event.data)).toEqual(["x".repeat(600 * 1024), "x".repeat(600 * 1024)]);
        expect(error).not.toHaveBeenCalled();
    });

    it.each([false, true])("preserves the exact limit with CRLF split=%s", async (split) => {
        const line = `data: ${"x".repeat(limit - 6)}`;
        const chunks = split ? [line + "\r\n\r", "\n" + doneFrame] : [line + "\r\n\r\n" + doneFrame];
        const { message, error, done } = openChunks(chunks.map((chunk) => encoder.encode(chunk)));
        await waitFor(() => expect(done).toHaveBeenCalledOnce());
        expect(message).toHaveBeenCalledOnce(); expect(error).not.toHaveBeenCalled();
    });

    it("preserves UTF-8 and CRLF split across individual bytes", async () => {
        const bytes = encoder.encode("data: Привет 日本語\r\n\r\n" + doneFrame);
        const { message, error, done } = openChunks(Array.from(bytes, (byte) => Uint8Array.of(byte)));
        await waitFor(() => expect(done).toHaveBeenCalledOnce());
        expect(message.mock.calls[0]![0].data).toBe("Привет 日本語");
        expect(error).not.toHaveBeenCalled();
    });

    it.each([
        `data: ${"x".repeat(limit)}\n\n`,
        `data: ${"x".repeat(limit / 2)}\ndata: ${"x".repeat(limit / 2)}\n\n`,
        `data: ${"x".repeat(limit)}`,
    ])("rejects oversized events and unfinished lines (%#)", async (frame) => {
        const { stream, message, error, done } = openChunks([encoder.encode(frame)]);
        await waitFor(() => expect(error).toHaveBeenCalledOnce());
        expect(message).not.toHaveBeenCalled(); expect(done).not.toHaveBeenCalled(); stream.close();
    });

    it("does not dispatch events after a callback closes the stream", async () => {
        const { stream, message, error, done } = openChunks([encoder.encode("data: first\n\ndata: second\n\n" + doneFrame)]);
        message.mockImplementation(() => stream.close());
        await waitFor(() => expect(message).toHaveBeenCalledOnce());
        expect(error).not.toHaveBeenCalled(); expect(done).not.toHaveBeenCalled();
    });
});

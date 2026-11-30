import { describe, expect, it, vi } from "vitest";
import { readAutopilotObservation } from "@/api/autopilot";
import { readAutopilotStream } from "@/hooks/useAutopilotStream";
import { autopilotFixture, autopilotObservation, autopilotTaskID } from "@/test/autopilot-fixtures";
import type { AutopilotObservation } from "@/types/autopilot";

const limit = 4 * 1024 * 1024;
const encoder = new TextEncoder();
const observation = autopilotObservation();
const frame = (value = observation, newline = "\n") =>
    [`id: ${value.watermark}`, `event: ${value.reset ? "reset" : "snapshot"}`, `data: ${JSON.stringify(value)}`, "", ""].join(newline);

// Control transport boundaries without opening a server or changing task state.
function response(chunks: (string | Uint8Array)[]) {
    const body = new ReadableStream<Uint8Array>({ start(controller) {
        for (const chunk of chunks) controller.enqueue(typeof chunk === "string" ? encoder.encode(chunk) : chunk);
        controller.close();
    } });
    return new Response(body, { headers: { "Content-Type": "text/event-stream" } });
}
async function collect(chunks: (string | Uint8Array)[]) {
    const frames: AutopilotObservation[] = [], activity = vi.fn();
    await readAutopilotStream(response(chunks), autopilotTaskID, new AbortController().signal, value => frames.push(value), activity);
    return { frames, activity };
}

describe("Autopilot SSE transport boundaries", () => {
    it.each(["combined", "events", "blocks"])("delivers nine valid snapshots over the aggregate limit in %s chunks", async mode => {
        const observations = Array.from({ length: 9 }, (_, index) => {
            const snapshot = autopilotFixture(index + 3);
            snapshot.messages = Array.from({ length: 128 }, (_, message) => ({
                id: `${String(message + 1).padStart(8, "0")}-1111-4111-8111-111111111111`,
                kind: "user", text: "x".repeat(4096), applied: true,
            }));
            const value = autopilotObservation(snapshot);
            expect(readAutopilotObservation(value, autopilotTaskID, String(value.watermark))).toEqual(value);
            return value;
        });
        const events = observations.map(value => frame(value)), bytes = encoder.encode(events.join(""));
        expect(bytes.length).toBeGreaterThan(limit);
        expect(events.every(event => encoder.encode(event).length < limit)).toBe(true);
        const chunks = mode === "combined" ? [bytes] : mode === "events" ? events
            : Array.from({ length: Math.ceil(bytes.length / 65536) }, (_, index) => bytes.slice(index * 65536, (index + 1) * 65536));
        const result = await collect(chunks);
        expect(result.frames).toEqual(observations);
        expect(result.activity).toHaveBeenCalledTimes(9);
    });

    it.each(["combined", "lines", "split-delimiter"])("accepts the exact event limit with CRLF in %s chunks", async mode => {
        const lines = frame().split("\n").filter(Boolean);
        const contentSize = lines.reduce((size, line) => size + line.length, 0);
        // A legal comment exercises the framing limit without inflating the domain snapshot.
        const comment = `:${"x".repeat(limit - contentSize - 1)}`;
        const text = [comment, ...lines, "", ""].join("\r\n");
        const chunks = mode === "combined" ? [text] : mode === "lines"
            ? [comment + "\r", "\n", ...lines.map(line => line + "\r\n"), "\r", "\n"]
            : [text.slice(0, -1), text.slice(-1)];
        expect((await collect(chunks)).frames).toEqual([observation]);
    });

    it("preserves UTF-8, heartbeat and snapshot/reset identities across single-byte chunks", async () => {
        const snapshot = autopilotFixture(); snapshot.task.goal = "Привет 日本語 🦝";
        const first = autopilotObservation(snapshot), reset = autopilotObservation(autopilotFixture(400), true);
        const bytes = encoder.encode(": heartbeat\r\n\r\n" + frame(first, "\r\n") + frame(reset, "\r\n"));
        const result = await collect(Array.from(bytes, byte => Uint8Array.of(byte)));
        expect(result.frames).toEqual([first, reset]);
        expect(result.activity).toHaveBeenCalledTimes(3);
    });

    it.each([
        [`data: ${"x".repeat(limit)}\n\n`],
        [`data: ${"x".repeat(limit)}`],
        [`:${"x".repeat(limit / 2 - 1)}\n`, `data: ${"x".repeat(limit / 2)}\n\n`],
        [`:${"x".repeat(limit / 2 - 1)}\n`, `data: ${"x".repeat(limit / 2)}`],
    ])("rejects oversized complete events and accumulated unfinished lines (%#)", async (...chunks) => {
        await expect(collect(chunks)).rejects.toThrow("frame is too large");
    });

    it("delivers complete events before rejecting an oversized tail in the same chunk", async () => {
        const onFrame = vi.fn();
        await expect(readAutopilotStream(response([frame() + `data: ${"x".repeat(limit)}`]), autopilotTaskID,
            new AbortController().signal, onFrame, () => {})).rejects.toThrow("frame is too large");
        expect(onFrame).toHaveBeenCalledExactlyOnceWith(observation);
    });

    it("dispatches complete events at EOF and discards an unterminated final event", async () => {
        const next = autopilotObservation(autopilotFixture(4));
        expect((await collect([frame() + frame(next).slice(0, -1)])).frames).toEqual([observation]);
        expect((await collect([frame(next)])).frames).toEqual([next]);
    });

    it.each([
        frame().replace("id: 3\n", ""),
        frame().replace("id: 3", "id: 03"),
        frame().replace("id: 3", "id: 4"),
        frame().replace("event: snapshot", "event: reset"),
        frame().replace(autopilotTaskID, "99999999-9999-4999-8999-999999999999"),
        frame({ ...observation, watermark: 4 }),
    ])("rejects invalid cursor, task, reset or watermark without callbacks (%#)", async text => {
        const onFrame = vi.fn(), onActivity = vi.fn();
        await expect(readAutopilotStream(response([text]), autopilotTaskID,
            new AbortController().signal, onFrame, onActivity)).rejects.toThrow();
        expect(onFrame).not.toHaveBeenCalled(); expect(onActivity).not.toHaveBeenCalled();
    });

    it.each([
        () => new Response(frame(), { headers: { "Content-Type": "application/json" } }),
        () => new Response(frame(), { status: 503, headers: { "Content-Type": "text/event-stream" } }),
        () => new Response(null, { headers: { "Content-Type": "text/event-stream" } }),
    ])("rejects unavailable responses before dispatch (%#)", async create => {
        const onFrame = vi.fn(), onActivity = vi.fn();
        await expect(readAutopilotStream(create(), autopilotTaskID,
            new AbortController().signal, onFrame, onActivity)).rejects.toThrow("stream unavailable");
        expect(onFrame).not.toHaveBeenCalled(); expect(onActivity).not.toHaveBeenCalled();
    });

    it("stops frame and activity callbacks when onFrame aborts a coalesced stream", async () => {
        const controller = new AbortController(), onActivity = vi.fn(), onFrame = vi.fn(() => controller.abort());
        await readAutopilotStream(response([frame() + ": heartbeat\n\n" + frame(autopilotObservation(autopilotFixture(4)))]),
            autopilotTaskID, controller.signal, onFrame, onActivity);
        expect(onFrame).toHaveBeenCalledExactlyOnceWith(observation);
        expect(onActivity).not.toHaveBeenCalled();
    });

    it("cancels a blocked reader without late callbacks", async () => {
        let started!: () => void;
        const reading = new Promise<void>(resolve => { started = resolve; });
        const cancel = vi.fn(), onFrame = vi.fn(), onActivity = vi.fn(), controller = new AbortController();
        const body = new ReadableStream<Uint8Array>({ pull() { started(); }, cancel });
        const pending = readAutopilotStream(new Response(body, { headers: { "Content-Type": "text/event-stream" } }),
            autopilotTaskID, controller.signal, onFrame, onActivity);
        await reading; controller.abort(); await pending;
        expect(cancel).toHaveBeenCalledOnce();
        expect(onFrame).not.toHaveBeenCalled(); expect(onActivity).not.toHaveBeenCalled();
    });

    it("cancels an already aborted stream without reading queued events", async () => {
        const controller = new AbortController(), onFrame = vi.fn(), onActivity = vi.fn(); controller.abort();
        await readAutopilotStream(response([frame()]), autopilotTaskID, controller.signal, onFrame, onActivity);
        expect(onFrame).not.toHaveBeenCalled(); expect(onActivity).not.toHaveBeenCalled();
    });
});

import { apiFetch } from "./client";
import { getAPIToken } from "./access";

export interface EventStream {
    onopen: (() => void) | null;
    onmessage: ((event: MessageEvent) => void) | null;
    onerror: (() => void) | null;
    addEventListener(type: "done", callback: (event: MessageEvent) => void): void;
    close(): void;
}

// Native EventSource cannot send an Authorization header.
export function openEventStream(url: string): EventStream {
    if (!getAPIToken()) return new EventSource(url) as unknown as EventStream;
    const controller = new AbortController();
    let closed = false;
    let done: ((event: MessageEvent) => void) | undefined;
    const stream: EventStream = {
        onopen: null,
        onmessage: null,
        onerror: null,
        addEventListener(_type, callback) {
            done = callback;
        },
        close() {
            closed = true;
            controller.abort();
        },
    };
    void (async () => {
        let reader: ReadableStreamDefaultReader<Uint8Array> | undefined;
        try {
            const response = await apiFetch(url, {
                signal: controller.signal,
                headers: { Accept: "text/event-stream" },
            });
            if (!response.ok || !response.body) throw new Error("Stream unavailable");
            if (closed) return;
            reader = response.body.getReader();
            stream.onopen?.();
            const decoder = new TextDecoder();
            let pending = "",
                data: string[] = [],
                type = "message",
                size = 0;
            while (!closed) {
                const chunk = await reader.read();
                if (chunk.done) break;
                pending += decoder.decode(chunk.value, { stream: true });
                // A read may contain several legal events; limit each event after parsing.
                let end: number;
                while ((end = pending.indexOf("\n")) !== -1 && !closed) {
                    const line = pending.slice(0, end).replace(/\r$/, "");
                    pending = pending.slice(end + 1);
                    size += line.length;
                    if (size > 1024 * 1024) throw new Error("Stream event too large");
                    if (line === "") {
                        if (data.length) {
                            const event = new MessageEvent(type, { data: data.join("\n") });
                            if (type === "done") done?.(event);
                            else if (type === "message") stream.onmessage?.(event);
                        }
                        data = [];
                        type = "message";
                        size = 0;
                    } else if (line.startsWith("data:")) data.push(line.slice(5).replace(/^ /, ""));
                    else if (line.startsWith("event:")) type = line.slice(6).trim();
                }
                // A trailing CR may be half of a split CRLF delimiter, not line content.
                const unfinished = pending.length - (pending.endsWith("\r") ? 1 : 0);
                if (!closed && size + unfinished > 1024 * 1024) throw new Error("Stream event too large");
            }
            if (!closed) stream.onerror?.();
        } catch {
            if (!closed) stream.onerror?.();
        } finally {
            await reader?.cancel().catch(() => undefined);
        }
    })();
    return stream;
}

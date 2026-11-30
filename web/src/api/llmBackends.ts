import { API_BASE, get } from "./client";
import type { LLMBackend } from "@/types/api";
import { array, boolean, decoder, nonempty, object, text } from "./validation";

// Read server-owned metadata without provider discovery, probes or credential fields.
export async function listLLMBackends(signal?: AbortSignal): Promise<LLMBackend[]> {
    const result = await get(
        `${API_BASE}/llm/backends`,
        undefined,
        signal,
        decoder(
            "LLM profile metadata",
            object({ backends: array(object({ id: nonempty, provider: text, model: text, enabled: boolean })) }),
        ),
    );
    if (!result || !Array.isArray(result.backends))
        throw new Error("The server returned invalid LLM profile metadata.");
    const seen = new Set<string>();
    return result.backends.map((row: unknown) => {
        if (
            !row ||
            typeof row !== "object" ||
            !("id" in row) ||
            typeof row.id !== "string" ||
            !row.id ||
            seen.has(row.id) ||
            !("provider" in row) ||
            typeof row.provider !== "string" ||
            !("model" in row) ||
            typeof row.model !== "string" ||
            !("enabled" in row) ||
            typeof row.enabled !== "boolean"
        )
            throw new Error("The server returned invalid LLM profile metadata.");
        seen.add(row.id);
        return { id: row.id, provider: row.provider, model: row.model, enabled: row.enabled };
    });
}

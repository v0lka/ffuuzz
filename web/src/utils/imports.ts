import type { RecordingImportSession } from "@/types/api";

export const MAX_IMPORT_BYTES = 10 * 1024 * 1024;
export type ImportFormat = "recordings" | "har" | "openapi";

export interface DetectedImport {
    format: ImportFormat;
    version?: string;
    sessions?: RecordingImportSession[];
    sourceCount?: number;
}

function isObject(value: unknown): value is Record<string, unknown> {
    return value !== null && typeof value === "object" && !Array.isArray(value);
}

// Detection selects the upload route; the server validates HAR/OpenAPI syntax.
export function detectImport(contents: string): DetectedImport {
    const text = contents.replace(/^\uFEFF/, "").trim();
    if (!text) throw new Error("The selected file is empty.");
    let parsed: unknown;
    try {
        parsed = JSON.parse(text);
    } catch {
        if (/^[{[]/.test(text)) throw new Error("Failed to parse JSON file");
        const version =
            /^(?:openapi|["']openapi["'])\s*:\s*["']?(3\.\d+[^\s"'#]*)/m.exec(text) ??
            /^(?:swagger|["']swagger["'])\s*:\s*["']?(2\.\d+[^\s"'#]*)/m.exec(text);
        if (version) return { format: "openapi", version: version[1] };
        throw new Error("Could not detect HAR, OpenAPI / Swagger, or FFUUZZ recordings. Check the file contents.");
    }
    if (isObject(parsed)) {
        if (isObject(parsed.log) && Array.isArray(parsed.log.entries)) {
            return {
                format: "har",
                version: typeof parsed.log.version === "string" ? parsed.log.version : undefined,
                sourceCount: parsed.log.entries.length,
            };
        }
        if (typeof parsed.openapi === "string" || typeof parsed.swagger === "string") {
            return { format: "openapi", version: String(parsed.openapi ?? parsed.swagger) };
        }
    }
    const sessions: unknown[] = Array.isArray(parsed)
        ? parsed
        : isObject(parsed) && Array.isArray(parsed.sessions)
          ? parsed.sessions
          : [parsed];
    if (sessions.length === 0) throw new Error("The file contains no recording sessions.");
    if (sessions.length > 10000) throw new Error("Import at most 10,000 recording sessions at a time.");
    const ids = new Set<string>();
    for (const session of sessions) {
        if (!isObject(session) || typeof session.id !== "string" || !session.id.trim() || !isObject(session.target)) {
            throw new Error("Invalid recording session format");
        }
        if (ids.has(session.id)) throw new Error("The file contains duplicate recording session IDs.");
        ids.add(session.id);
    }
    return { format: "recordings", sessions: sessions as RecordingImportSession[], sourceCount: sessions.length };
}

export function validateImportOptions(format: ImportFormat, excludePatterns: string, baseURL: string): string | null {
    if (format === "har") {
        const patterns = excludePatterns
            .split(/[\r\n,]/)
            .map((p) => p.trim())
            .filter(Boolean);
        if (patterns.length > 64) return "Use at most 64 exclude patterns.";
        if (patterns.some((p) => new TextEncoder().encode(p).length > 2048))
            return "Each exclude pattern must be at most 2,048 bytes.";
        if (new TextEncoder().encode(excludePatterns.trim()).length > 16 * 1024)
            return "Exclude patterns must fit within 16 KiB in total.";
    }
    if (format === "openapi" && baseURL.trim()) {
        try {
            const url = new URL(baseURL.trim());
            if (
                !["http:", "https:"].includes(url.protocol) ||
                !url.hostname ||
                url.username ||
                url.password ||
                url.hash ||
                url.search
            ) {
                return "Use an HTTP or HTTPS base URL without credentials, a query, or a fragment.";
            }
        } catch {
            return "Enter a valid HTTP or HTTPS base URL.";
        }
        if (new TextEncoder().encode(baseURL.trim()).length > 16 * 1024) return "Base URL must fit within 16 KiB.";
    }
    return null;
}

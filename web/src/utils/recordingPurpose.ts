import type { RecordingKind, RecordingSource } from "@/types/api";

export const recordingKindLabels: Record<RecordingKind, string> = {
    independent: "Independent examples",
    scenario: "Scenario",
    unclassified: "Choose purpose",
};
export const recordingKindDescriptions: Record<RecordingKind, string> = {
    independent: "Each request is tested separately as an independent example.",
    scenario:
        "Requests are replayed in their stored order as one session. Use this for steps that depend on earlier requests.",
    unclassified: "This older recording needs an explicit purpose before a campaign can start.",
};
export const recordingSourceLabels: Record<RecordingSource, string> = {
    legacy: "Legacy",
    proxy: "Proxy",
    har: "HAR import",
    openapi: "OpenAPI import",
    crawl: "Crawler",
    json: "JSON import",
};

// Only a bounded UUID is retained from this known public validation error.
export function recordingKindErrorId(message: string): string | undefined {
    if (message.length > 512) return undefined;
    return /\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b/i.exec(message)?.[0];
}

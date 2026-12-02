import type { RecordingEntryPageView, RecordingSession } from "@/types/api";
import { recordingFixture } from "./api-fixtures";

export const recordingEntryID = "10b69372-b1f7-4b15-98de-0ad974b9d174";
export const recordingMetadataFixture: RecordingSession = {
    ...recordingFixture, id: recordingEntryID, entries: undefined, entry_count: 43,
};

// Original positions remain stable across pages and later appended exchanges.
export function recordingEntryPageFixture(offset = 0, total = 43, limit = 20): RecordingEntryPageView {
    const count = Math.max(0, Math.min(limit, total - offset));
    return {
        recording_id: recordingEntryID, offset, max_body_bytes: 65_536,
        items: Array.from({ length: count }, (_, index) => ({
            request_id: `request-${offset + index}`, started_at: recordingFixture.created_at, duration_ms: offset + index,
            request: { method: "POST", path: `/entry-${offset + index}`, body_b64: btoa(`request-${offset + index}`), body_truncated: false },
            response: { status: 200, body_b64: btoa(`response-${offset + index}`), body_truncated: false },
        })),
        ...(offset + count < total ? { next_offset: offset + count } : {}),
    };
}

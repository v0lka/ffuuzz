import type { BrowserCaptureSession } from "@/types/browserCapture";

export const browserSessionID = "55555555-1111-4111-8111-111111111111";
export const browserRecordingID = "66666666-1111-4111-8111-111111111111";
export function browserSessionFixture(changes: Partial<BrowserCaptureSession> = {}): BrowserCaptureSession {
    return {
        id: browserSessionID, target_url: "https://shop.example.test/products", allowed_origins: ["https://shop.example.test:443"],
        status: "running", created_at: "2026-11-02T10:00:00Z", started_at: "2026-11-02T10:00:01Z", updated_at: "2026-11-02T10:00:20Z",
        partial: false, process_exited: false, profile_removed: false, finalization_pending: false,
        stats: { requests: 12, attempted: 10, saved: 8, failed: 0, blocked: 2, in_flight: 2, truncated: 0 }, ...changes,
    };
}

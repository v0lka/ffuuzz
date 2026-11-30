import type { CaptureFailures, CaptureStatus } from "@/types/control-api.generated";

// Counts describe live recorder write acknowledgements within one process lifetime.
export const captureFailuresFixture: CaptureFailures = { admission_timeout: 0, write_timeout: 0, canceled: 0, storage_limit: 0, invalid_record: 0, closed: 0, write_error: 0 };
export const captureStatusFixture: CaptureStatus = {
    available: true, since: "2026-10-19T10:00:00Z", attempted: 9, saved: 4, failed: 3, in_flight: 2,
    failures: { ...captureFailuresFixture, admission_timeout: 1, write_error: 2 },
    last_failure_at: "2026-10-19T10:01:00Z", last_failure_reason: "write_error",
};
export const emptyCaptureFixture: CaptureStatus = { available: true, since: captureStatusFixture.since, attempted: 0, saved: 0, failed: 0, in_flight: 0, failures: captureFailuresFixture };
export const unavailableCaptureFixture: CaptureStatus = { ...emptyCaptureFixture, available: false, since: "0001-01-01T00:00:00Z" };

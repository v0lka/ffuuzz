import type {
    BrowserAvailability as WireBrowserAvailability,
    BrowserCaptureConfig as WireBrowserCaptureConfig,
    BrowserCaptureRecording as WireBrowserCaptureRecording,
    BrowserCaptureRecordingsPage as WireBrowserCaptureRecordingsPage,
    BrowserCaptureSession as WireBrowserCaptureSession,
    BrowserCaptureSessionsPage as WireBrowserCaptureSessionsPage,
} from "./control-api.generated";

// UI projections narrow known states and normalize the contract's nullable lists.
export const browserCaptureStates = [
    "starting",
    "running",
    "stopping",
    "flushing",
    "completed",
    "failed",
    "interrupted",
] as const;
export type BrowserCaptureState = (typeof browserCaptureStates)[number];
export type BrowserCaptureConfig = Omit<WireBrowserCaptureConfig, "allowed_origins"> & { allowed_origins: string[] };
export type BrowserAvailability = WireBrowserAvailability;
export type BrowserCaptureSession = Omit<WireBrowserCaptureSession, "status" | "allowed_origins"> & {
    status: BrowserCaptureState;
    allowed_origins: string[];
};
export type BrowserCaptureRecording = WireBrowserCaptureRecording;
export type BrowserCapturePage<T> = Omit<WireBrowserCaptureSessionsPage, "items"> & { items: T[] };
export type BrowserCaptureRecordingsPage = Omit<WireBrowserCaptureRecordingsPage, "items"> & {
    items: BrowserCaptureRecording[];
};
export const browserCaptureActive = (session?: BrowserCaptureSession) =>
    !!session &&
    (["starting", "running", "stopping", "flushing"].includes(session.status) || session.finalization_pending);
export const browserCaptureLabels: Record<BrowserCaptureState, string> = {
    starting: "Starting Chrome",
    running: "Recording active",
    stopping: "Closing browser",
    flushing: "Saving remaining traffic",
    completed: "Recording ended",
    failed: "Session failed",
    interrupted: "Session interrupted",
};

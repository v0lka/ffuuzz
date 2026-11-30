import { runCompletionReasonValues, type RunCompletionReason } from "@/types/control-api.generated";

// Shared labels preserve the distinction between limits, user stops and runtime interruption.
const completionLabels: Record<RunCompletionReason, string> = {
    COMPLETED: "Completed",
    TEST_LIMIT: "Test limit reached",
    REQUEST_LIMIT: "Request limit reached",
    DURATION_LIMIT: "Duration limit reached",
    USER_STOPPED: "Stopped by user",
    RUNTIME_SHUTDOWN: "Server shut down",
    PROCESS_INTERRUPTED: "Process interrupted",
    CANCELED: "Canceled",
    EXECUTION_FAILED: "Execution failed",
    STARTUP_FAILED: "Startup failed",
    STORAGE_LIMIT: "Storage limit reached",
};

export function runCompletionLabel(reason?: string): string {
    if (!reason) return "Not recorded";
    const known = runCompletionReasonValues.find((value) => value === reason);
    return known ? completionLabels[known] : "Other completion reason";
}

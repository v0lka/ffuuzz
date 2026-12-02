import type { QueryState } from "@tanstack/react-query";
import type { RecordingSession } from "@/types/api";

const FAST_MS = 1_000;
const QUIET_MAX_MS = 10_000;
const ERROR_MAX_MS = 30_000;
type RecordingQuery = {
    queryHash: string;
    state: Pick<
        QueryState<RecordingSession[]>,
        "data" | "dataUpdateCount" | "errorUpdateCount" | "status" | "isInvalidated"
    >;
};

// Each observed filter has a bounded polling cadence, without assuming capture availability means activity.
export function createRecordingPollInterval() {
    let hash: string | undefined;
    let data: RecordingSession[] | undefined;
    let successes = 0,
        failures = 0,
        quiet = 0,
        errors = 0;
    let invalidated = false,
        interval = FAST_MS;
    return (query: RecordingQuery) => {
        const state = query.state;
        if (query.queryHash !== hash) {
            hash = query.queryHash;
            data = undefined;
            successes = failures = quiet = errors = 0;
            invalidated = false;
            interval = FAST_MS;
        }
        if (state.isInvalidated && !invalidated) {
            invalidated = true;
            quiet = errors = 0;
            interval = FAST_MS;
        }
        // Query callbacks can run repeatedly for the same result; count each completed read once.
        if (state.status === "error" && state.errorUpdateCount !== failures) {
            failures = state.errorUpdateCount;
            errors++;
            quiet = 0;
            interval = Math.min(ERROR_MAX_MS, 2_000 * 2 ** Math.min(errors - 1, 4));
        } else if (state.status === "success" && state.dataUpdateCount !== successes) {
            successes = state.dataUpdateCount;
            // TanStack Query shares unchanged data, including unchanged recording entry counts.
            quiet = state.data !== data || errors > 0 || invalidated ? 0 : quiet + 1;
            data = state.data;
            errors = 0;
            invalidated = false;
            interval = Math.min(QUIET_MAX_MS, FAST_MS * 2 ** Math.min(quiet, 4));
        }
        return interval;
    };
}

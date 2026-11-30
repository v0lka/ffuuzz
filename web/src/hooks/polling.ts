// Slow failed reads while retaining automatic recovery when the server returns.
export function readPollInterval(query: { state: { status: string } }, interval: number | false): number | false {
    return interval === false ? false : query.state.status === "error" ? Math.max(interval, 30_000) : interval;
}

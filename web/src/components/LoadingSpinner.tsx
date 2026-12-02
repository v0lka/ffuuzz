export function LoadingSpinner() {
    return (
        <div role="status" aria-label="Loading" className="flex items-center justify-center gap-3 p-12 min-w-0">
            <span className="loading loading-spinner loading-lg text-primary" aria-hidden="true" />
            <span className="text-sm opacity-70">Loading…</span>
        </div>
    );
}

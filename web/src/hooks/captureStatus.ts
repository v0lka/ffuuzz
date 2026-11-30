import { useCallback, useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { getCaptureStatus } from "@/api/captureStatus";

export const captureStatusKey = ["capture-status"] as const;
export const CAPTURE_STATUS_INTERVAL_MS = 5_000;
const MANUAL_REFRESH_INTERVAL_MS = 1_000;

// This process-wide snapshot does not change when catalogue filters or imports change.
export function useCaptureStatus() {
    const query = useQuery({
        queryKey: captureStatusKey,
        queryFn: ({ signal }) => getCaptureStatus(signal),
        staleTime: CAPTURE_STATUS_INTERVAL_MS,
        refetchInterval: (current) =>
            !current.state.error && current.state.data?.available !== false ? CAPTURE_STATUS_INTERVAL_MS : false,
        refetchIntervalInBackground: false,
        retry: false,
        refetchOnWindowFocus: false,
        refetchOnReconnect: false,
    });
    const nextRefreshAt = useRef(0);
    const [cooldown, setCooldown] = useState(false);

    // Manual recovery is rate limited and never replaces an already running read.
    useEffect(() => {
        if (!cooldown) return;
        const timer = setTimeout(() => setCooldown(false), Math.max(0, nextRefreshAt.current - Date.now()));
        return () => clearTimeout(timer);
    }, [cooldown]);
    const refresh = useCallback(() => {
        if (query.isFetching || Date.now() < nextRefreshAt.current || document.visibilityState === "hidden") return;
        nextRefreshAt.current = Date.now() + MANUAL_REFRESH_INTERVAL_MS;
        setCooldown(true);
        void query.refetch({ cancelRefetch: false });
    }, [query.isFetching, query.refetch]);

    return { ...query, refresh, refreshDisabled: query.isFetching || cooldown };
}

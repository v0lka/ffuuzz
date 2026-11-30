import { readPollInterval } from "@/hooks/polling";
import { useQuery } from "@tanstack/react-query";
import { API_BASE, get } from "@/api/client";
import { array, decoder, object, oneOf, refine, text } from "@/api/validation";
import { isUUID } from "@/utils/id";

const readTrafficActivity = decoder(
    "traffic activity",
    array(
        object({
            id: refine(text, isUUID),
            kind: oneOf("browser", "crawl"),
            phase: oneOf("starting", "running", "stopping", "saving", "attention"),
        }),
    ),
);
export const trafficActivityKey = ["traffic", "activity"] as const;
export type TrafficActivity = ReturnType<typeof readTrafficActivity>[number];

export function useTrafficActivity() {
    return useQuery({
        queryKey: trafficActivityKey,
        queryFn: ({ signal }) => get(`${API_BASE}/traffic/activity`, undefined, signal, readTrafficActivity),
        refetchInterval: (query) =>
            readPollInterval(query, query.state.data?.some((item) => item.phase !== "attention") ? 2000 : 8000),
        staleTime: 1000,
        retry: false,
    });
}

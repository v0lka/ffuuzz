import { useQuery } from "@tanstack/react-query";
import { getMLCapabilities } from "@/api/ml";

export function useMLCapabilities(enabled: boolean) {
    return useQuery({
        queryKey: ["ml-capabilities"],
        queryFn: ({ signal }) => getMLCapabilities(signal),
        enabled,
        retry: false,
    });
}

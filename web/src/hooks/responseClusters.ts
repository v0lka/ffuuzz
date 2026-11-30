import { useQuery } from "@tanstack/react-query";
import { getResponseClusterRun, listResponseClusterItems } from "@/api/responseClusters";

export const responseClusterKeys = {
    detail: (id: string) => ["responseClusters", "run", id] as const,
    items: (id: string, offset: number) => ["responseClusters", "items", id, offset] as const,
};

// Historical results are immutable; no query starts work or polls.
const readOptions = { retry: false, refetchOnWindowFocus: false, refetchOnReconnect: false } as const;
export const useResponseClusterRun = (id: string) =>
    useQuery({
        queryKey: responseClusterKeys.detail(id),
        queryFn: ({ signal }) => getResponseClusterRun(id, signal),
        enabled: !!id,
        staleTime: Infinity,
        ...readOptions,
    });
export const useResponseClusterItems = (id: string, offset: number) =>
    useQuery({
        queryKey: responseClusterKeys.items(id, offset),
        queryFn: ({ signal }) => listResponseClusterItems(id, offset, signal),
        enabled: !!id,
        staleTime: Infinity,
        ...readOptions,
    });

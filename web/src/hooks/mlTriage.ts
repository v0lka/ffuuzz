import { useQuery } from "@tanstack/react-query";
import { getMLTriageModel, getMLTriageRun, listMLTriageItems } from "@/api/mlTriage";

export const mlTriageKeys = {
    model: (id: string) => ["mlTriage", "model", id] as const,
    run: (id: string) => ["mlTriage", "run", id] as const,
    items: (id: string, offset: number) => ["mlTriage", "items", id, offset] as const,
};
// Saved receipts are immutable. Reading feedback or changing focus starts no work.
const options = { retry: false, refetchOnWindowFocus: false, refetchOnReconnect: false, staleTime: Infinity } as const;
export const useMLTriageModel = (id: string) =>
    useQuery({
        queryKey: mlTriageKeys.model(id),
        queryFn: ({ signal }) => getMLTriageModel(id, signal),
        enabled: !!id,
        ...options,
    });
export const useMLTriageRun = (id: string) =>
    useQuery({
        queryKey: mlTriageKeys.run(id),
        queryFn: ({ signal }) => getMLTriageRun(id, signal),
        enabled: !!id,
        ...options,
    });
export const useMLTriageItems = (id: string, offset: number) =>
    useQuery({
        queryKey: mlTriageKeys.items(id, offset),
        queryFn: ({ signal }) => listMLTriageItems(id, offset, signal),
        enabled: !!id,
        ...options,
    });

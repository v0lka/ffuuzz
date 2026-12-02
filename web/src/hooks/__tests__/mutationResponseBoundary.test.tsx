import { act, renderHook } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import { queryKeys, useCreateCampaign } from "../queries";
import { defaultCampaignConfig } from "@/utils/campaignConfig";

afterEach(() => vi.unstubAllGlobals());

// A successful HTTP status cannot trigger UI success before its receipt is valid.
it("keeps cached campaigns and mutation failure when a POST returns malformed success JSON", async () => {
    const fetcher = vi.fn().mockResolvedValue(new Response('{"id":"c1","status":"CREATED"}'));
    vi.stubGlobal("fetch", fetcher);
    const client = new QueryClient({ defaultOptions: { mutations: { retry: false }, queries: { gcTime: Infinity } } });
    const cached = [{ id: "existing", name: "Existing" }];
    client.setQueryData(queryKeys.campaigns.all, cached);
    const invalidate = vi.spyOn(client, "invalidateQueries");
    const onSuccess = vi.fn();
    const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    const { result, unmount } = renderHook(() => useCreateCampaign(), { wrapper });
    try {
        await act(async () => {
            await expect(result.current.mutateAsync({ name: "New", recording_ids: ["r1"], config: defaultCampaignConfig }, { onSuccess })).rejects.toThrow("Acceptance is unknown");
        });
        expect(fetcher).toHaveBeenCalledOnce(); expect(onSuccess).not.toHaveBeenCalled();
        expect(invalidate).not.toHaveBeenCalled();
        expect(client.getQueryData(queryKeys.campaigns.all)).toBe(cached);
        expect(client.getQueryState(queryKeys.campaigns.all)?.isInvalidated).toBe(false);
    } finally { unmount(); client.clear(); }
});

import { afterEach, expect, it, vi } from "vitest";
import { act, renderHook, waitFor } from "@testing-library/react";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { useCampaignStream } from "@/hooks/useSSE";
import { useAutopilotStream } from "@/hooks/useAutopilotStream";
import { autopilotTaskID } from "@/test/autopilot-fixtures";
import { createAppQueryClient } from "@/App";

vi.mock("@/desktop", () => ({ isDesktop: () => true, localAPIAvailableOffline: () => true }));

afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals(); });

it("executes local reads and explicit commands while the network manager is offline", async () => {
    const previous = onlineManager.isOnline();
    const client = createAppQueryClient();
    onlineManager.setOnline(false);
    try {
        const read = vi.fn().mockResolvedValue("saved results");
        expect(await client.fetchQuery({ queryKey: ["desktop-offline-read"], queryFn: read })).toBe("saved results");
        const command = vi.fn().mockResolvedValue("accepted");
        const mutation = client.getMutationCache().build(client, { mutationFn: command });
        expect(await mutation.execute(undefined)).toBe("accepted");
        expect(read).toHaveBeenCalledOnce();
        expect(command).toHaveBeenCalledOnce();
    } finally { client.clear(); onlineManager.setOnline(previous); }
});

it("keeps the local campaign stream open when macOS reports an offline network", () => {
    vi.spyOn(navigator, "onLine", "get").mockReturnValue(false);
    const close = vi.fn();
    const constructor = vi.spyOn(globalThis, "EventSource").mockImplementation(function () {
        return { onopen: null, onmessage: null, onerror: null, addEventListener: vi.fn(), close } as unknown as EventSource;
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
    const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    const { result, unmount } = renderHook(() => useCampaignStream("c1", true), { wrapper });
    expect(constructor).toHaveBeenCalledOnce();
    expect(result.current.connectionState).toBe("connecting");
    act(() => window.dispatchEvent(new Event("offline")));
    expect(close).not.toHaveBeenCalled();
    expect(result.current.connectionState).toBe("connecting");
    unmount(); client.clear();
});

it("keeps local Autopilot observation connected without internet and sends only a read", async () => {
    vi.spyOn(navigator, "onLine", "get").mockReturnValue(false);
    const fetcher = vi.fn().mockImplementation(() => new Promise(() => {}));
    vi.stubGlobal("fetch", fetcher);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
    const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    const { result, unmount } = renderHook(() => useAutopilotStream(autopilotTaskID, true), { wrapper });
    await waitFor(() => expect(fetcher).toHaveBeenCalledOnce());
    act(() => window.dispatchEvent(new Event("offline")));
    expect(result.current.phase).not.toBe("offline");
    expect(fetcher.mock.calls[0]![1].signal.aborted).toBe(false);
    expect(fetcher.mock.calls[0]![1].method).toBeUndefined();
    unmount(); client.clear();
});

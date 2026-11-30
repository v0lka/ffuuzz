import { act, renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { Campaign } from "@/types/api";
import * as api from "@/api/campaigns";
import { queryKeys, useStartCampaign, useStopCampaign } from "../queries";
import { useRenameCampaign } from "../useRenameCampaign";

vi.mock("@/api/campaigns", () => ({ updateCampaign: vi.fn(), startCampaign: vi.fn(), stopCampaign: vi.fn() }));
let client: QueryClient;
const detail = queryKeys.campaigns.detail("c1"), list = queryKeys.campaigns.list({ offset: 50 });
const campaign: Campaign = { id: "c1", name: "Before", status: "CREATED", active_run_id:"55555555-5555-4555-8555-555555555555", created_at: "2026-10-18T00:00:00Z", updated_at: "2026-10-18T00:00:00Z" };
const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
beforeEach(() => {
    vi.resetAllMocks();
    client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: Infinity }, mutations: { retry: false } } });
    client.setQueryData(detail, campaign); client.setQueryData(list, [campaign, { ...campaign, id: "c2" }]);
});

describe("safe optimistic campaign names", () => {
    it("shows a pending name in cached pages and accepts the canonical server name", async () => {
        let resolve!: (value: Campaign) => void;
        vi.mocked(api.updateCampaign).mockImplementation(() => new Promise(value => { resolve = value; }));
        const { result } = renderHook(() => useRenameCampaign("c1"), { wrapper });
        act(() => result.current.mutate("New name"));
        await waitFor(() => expect(client.getQueryData(detail)).toMatchObject({ name: "New name", status: "CREATED" }));
        expect(client.getQueryData<Campaign[]>(list)?.map(value => value.name)).toEqual(["New name", "Before"]);
        expect(result.current.isPending).toBe(true);
        await act(async () => { resolve({ ...campaign, name: "Canonical name" }); });
        await waitFor(() => expect(result.current.isSuccess).toBe(true));
        expect(client.getQueryData(detail)).toMatchObject({ name: "Canonical name", created_at: campaign.created_at });
        expect(api.updateCampaign).toHaveBeenCalledExactlyOnceWith("c1", { name: "New name" });
    });

    it("rolls back only the name on failure and preserves a concurrent status update", async () => {
        let reject!: (reason: Error) => void;
        vi.mocked(api.updateCampaign).mockImplementation(() => new Promise((_resolve, value) => { reject = value; }));
        const { result } = renderHook(() => useRenameCampaign("c1"), { wrapper });
        act(() => result.current.mutate("Temporary"));
        await waitFor(() => expect(api.updateCampaign).toHaveBeenCalledOnce());
        client.setQueryData<Campaign>(detail, old => ({ ...old!, status: "RUNNING", tests_done: 99 }));
        await act(async () => { reject(new Error("Conflict")); });
        await waitFor(() => expect(result.current.isError).toBe(true));
        expect(client.getQueryData(detail)).toMatchObject({ name: "Before", status: "RUNNING", tests_done: 99 });
        expect(client.getQueryData<Campaign[]>(list)?.[0]?.name).toBe("Before");
        expect(api.updateCampaign).toHaveBeenCalledOnce();
    });

    it("does not roll back another writer's newer name", async () => {
        let reject!: (reason: Error) => void;
        vi.mocked(api.updateCampaign).mockImplementation(() => new Promise((_resolve, value) => { reject = value; }));
        const { result } = renderHook(() => useRenameCampaign("c1"), { wrapper });
        act(() => result.current.mutate("Temporary"));
        await waitFor(() => expect(api.updateCampaign).toHaveBeenCalledOnce());
        client.setQueryData(detail, { ...campaign, name: "Other writer" });
        await act(async () => { reject(new Error("Conflict")); });
        await waitFor(() => expect(result.current.isError).toBe(true));
        expect(client.getQueryData(detail)).toMatchObject({ name: "Other writer" });
    });

    it.each(["start", "stop"])("keeps %s server-confirmed and never retries the command", async action => {
        const current: Campaign = { ...campaign, status: action === "stop" ? "RUNNING" : "CREATED" };
        client.setQueryData(detail, current);
        const command = action === "start" ? api.startCampaign : api.stopCampaign;
        let reject!: (reason: Error) => void;
        vi.mocked(command).mockImplementation(() => new Promise((_resolve, value) => { reject = value; }));
        const { result } = renderHook(() => action === "start" ? useStartCampaign() : useStopCampaign(), { wrapper });
        act(() => result.current.mutate("c1"));
        await waitFor(() => expect(command).toHaveBeenCalledOnce());
        expect(client.getQueryData(detail)).toEqual(current);
        await act(async () => { reject(new Error("Unavailable")); });
        await waitFor(() => expect(result.current.isError).toBe(true));
        expect(client.getQueryData(detail)).toEqual(current);
        expect(command).toHaveBeenCalledOnce();
    });
});

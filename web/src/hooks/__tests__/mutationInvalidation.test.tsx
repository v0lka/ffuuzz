import { act, renderHook } from "@testing-library/react";
import { QueryClient, QueryClientProvider, type QueryKey } from "@tanstack/react-query";
import { beforeEach, describe, expect, it, vi, type Mock } from "vitest";
import * as hooks from "@/hooks/queries";

const mocks = vi.hoisted(() => ({
    importRecordings: vi.fn(), importHAR: vi.fn(), importOpenAPI: vi.fn(),
    deleteRecording: vi.fn(), deleteRecordingsByPrefix: vi.fn(),
    createCampaign: vi.fn(), quickCreateCampaign: vi.fn(), startCampaign: vi.fn(),
    stopCampaign: vi.fn(), addRecordingsToCampaign: vi.fn(), updateCampaign: vi.fn(),
    updateConfig: vi.fn(),
}));
vi.mock("@/api/recordings", () => mocks);
vi.mock("@/api/campaigns", () => mocks);
vi.mock("@/api/config", () => mocks);

const filter = { scheme: "https", host: "example.test", port: 443, path_prefix: "/api" };
const file = new File(["{}"], "traffic.json");
const sessions = [{ id: "r1", schema_version: 1, created_at: "", target: { ...filter, path: "/" } }];
const update = { name: "renamed" };
const config = { workers: 9 };
const { queryKeys: keys } = hooks;

interface ActionCase {
    name: string;
    useSubmit: () => () => Promise<unknown>;
    api: Mock;
    args: unknown[];
    invalidations: QueryKey[];
    group: string;
}
const cases: ActionCase[] = [
    {
        name: "import recordings",
        useSubmit: () => { const action = hooks.useImportRecordings(); return () => action.mutateAsync(sessions); },
        api: mocks.importRecordings,
        args: [sessions],
        invalidations: [keys.recordings.all],
        group: "recordings",
    },
    {
        name: "import HAR",
        useSubmit: () => { const action = hooks.useImportHAR(); return () => action.mutateAsync({ file, excludePatterns: "/health" }); },
        api: mocks.importHAR,
        args: [file, "/health"],
        invalidations: [keys.recordings.all],
        group: "recordings",
    },
    {
        name: "import OpenAPI",
        useSubmit: () => { const action = hooks.useImportOpenAPI(); return () => action.mutateAsync({ file, baseURL: "https://example.test" }); },
        api: mocks.importOpenAPI,
        args: [file, "https://example.test"],
        invalidations: [keys.recordings.all],
        group: "recordings",
    },
    {
        name: "delete recording",
        useSubmit: () => { const action = hooks.useDeleteRecording(); return () => action.mutateAsync("r1"); },
        api: mocks.deleteRecording,
        args: ["r1"],
        invalidations: [keys.recordings.all],
        group: "recordings",
    },
    {
        name: "delete recordings by prefix",
        useSubmit: () => { const action = hooks.useDeleteRecordingsByPrefix(); return () => action.mutateAsync(filter); },
        api: mocks.deleteRecordingsByPrefix,
        args: [filter],
        invalidations: [keys.recordings.all],
        group: "recordings",
    },
    {
        name: "add recordings",
        useSubmit: () => { const action = hooks.useAddRecordingsToCampaign(); return () => action.mutateAsync({ campaignId: "c1", filter }); },
        api: mocks.addRecordingsToCampaign,
        args: ["c1", filter],
        invalidations: [keys.campaigns.all],
        group: "campaigns",
    },
    {
        name: "update campaign",
        useSubmit: () => { const action = hooks.useUpdateCampaign(); return () => action.mutateAsync({ id: "c1", req: update }); },
        api: mocks.updateCampaign,
        args: ["c1", update],
        invalidations: [keys.campaigns.detail("c1"), keys.campaigns.all, keys.campaigns.config("c1")],
        group: "campaigns",
    },
    {
        name: "update configuration",
        useSubmit: () => { const action = hooks.useUpdateConfig(); return () => action.mutateAsync(config); },
        api: mocks.updateConfig,
        args: [config],
        invalidations: [keys.config],
        group: "config",
    },
];
const cachedKeys = [
    keys.recordings.all, keys.recordings.list({ host: "example.test" }),
    keys.recordings.detail("r1"), keys.recordings.tree, keys.recordings.treePages(), ["recordings", "choices"],
    keys.campaigns.all, keys.campaigns.list({ status: "RUNNING" }),
    keys.campaigns.detail("c1"), keys.campaigns.config("c1"),
    keys.campaigns.stats("c1"), keys.campaigns.detail("other"),
    keys.config, keys.findings.detail("f1"), ["dashboard", "summary"],
];

describe.each(cases)("$name cache contract", tc => {
    beforeEach(() => vi.resetAllMocks());

    it.each([true, false])("preserves arguments, results and invalidation on success=%s", async success => {
        const client = new QueryClient({
            defaultOptions: { queries: { gcTime: Infinity }, mutations: { retry: false } },
        });
        for (const key of cachedKeys) client.setQueryData(key, { cached: true });
        const invalidate = vi.spyOn(client, "invalidateQueries");
        const value = { result: "API response" };
        const error = new Error("API unavailable");
        if (success) tc.api.mockResolvedValue(value);
        else tc.api.mockRejectedValue(error);
        const wrapper = ({ children }: { children: React.ReactNode }) => (
            <QueryClientProvider client={client}>{children}</QueryClientProvider>
        );
        const { result, unmount } = renderHook(tc.useSubmit, { wrapper });
        try {
            await act(async () => {
                if (success) expect(await result.current()).toBe(value);
                else await expect(result.current()).rejects.toBe(error);
            });
            expect(tc.api).toHaveBeenCalledExactlyOnceWith(...tc.args);
            expect(invalidate.mock.calls.map(([options]) => options?.queryKey))
                .toEqual(success ? tc.invalidations : []);
            for (const key of cachedKeys) {
                expect(client.getQueryState(key)?.isInvalidated, JSON.stringify(key))
                    .toBe(success && key[0] === tc.group);
                expect(client.getQueryData(key)).toEqual({ cached: true });
            }
        } finally {
            unmount();
            client.clear();
            invalidate.mockRestore();
        }
    });
});

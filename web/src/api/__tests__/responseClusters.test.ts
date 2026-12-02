import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createResponseClusters, getResponseClusterRun, listResponseClusterItems, listResponseClusters } from "@/api/responseClusters";
import { setAPIToken } from "@/api/access";
import { insufficientClusterRun, responseClusterItem, responseClusterRun } from "@/test/response-cluster-fixtures";

const fetcher = vi.fn(); const reply = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value });
beforeEach(() => { fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => { setAPIToken(""); vi.unstubAllGlobals(); });

describe("Offline response clustering transport", () => {
    it("sends one explicit POST with shared access headers and encoded campaign identity", async () => {
        setAPIToken("cluster-test-token"); fetcher.mockResolvedValueOnce(reply({ ...responseClusterRun, campaign_id: "campaign/one" }, 201));
        const input = { clusters: 3, seed: 0, finding_ids: ["finding-1"] }; await createResponseClusters("campaign/one", input);
        expect(fetcher).toHaveBeenCalledTimes(1); expect(fetcher.mock.calls[0]![0]).toBe("/api/v1/campaigns/campaign%2Fone/response-clusters"); const init = fetcher.mock.calls[0]![1]; expect(init.method).toBe("POST"); expect(JSON.parse(init.body)).toEqual(input); expect(new Headers(init.headers).get("Authorization")).toBe("Bearer cluster-test-token"); expect(new Headers(init.headers).has("Idempotency-Key")).toBe(false);
    });
    it("reads immutable run and item identities with bounded pagination and HTTP 204", async () => {
        fetcher.mockResolvedValueOnce(reply([responseClusterRun])).mockResolvedValueOnce(reply({ ...responseClusterRun, run_id: "run/one" })).mockResolvedValueOnce(reply([responseClusterItem])).mockResolvedValueOnce(reply(undefined, 204)).mockResolvedValueOnce(reply(undefined, 204));
        expect(await listResponseClusters("campaign-1", 20)).toEqual([responseClusterRun]); await getResponseClusterRun("run/one"); expect(await listResponseClusterItems("run/one", 50)).toEqual([responseClusterItem]); expect(await listResponseClusters("campaign-1", 40)).toEqual([]); expect(await listResponseClusterItems("run/one", 100)).toEqual([]);
        expect(fetcher.mock.calls[0]![0]).toBe("/api/v1/campaigns/campaign-1/response-clusters?limit=20&offset=20"); expect(fetcher.mock.calls[1]![0]).toBe("/api/v1/response-clusters/run%2Fone"); expect(fetcher.mock.calls[2]![0]).toBe("/api/v1/response-clusters/run%2Fone/items?limit=50&offset=50");
    });
    it("retains valid zeros and insufficient_data without fabricating completed groups", async () => {
        fetcher.mockResolvedValueOnce(reply([responseClusterItem])).mockResolvedValueOnce(reply(insufficientClusterRun)); expect((await listResponseClusterItems("run-1"))[0]).toMatchObject({ cluster_id: 0, distance: 0, exchange_index: 0, captured_bytes: 0 }); expect((await getResponseClusterRun("insufficient-run")).status).toBe("insufficient_data");
    });
    it.each([{ selected: 6 }, { clustered: NaN }, { excluded: -1 }, { effective_clusters: 3 }, { vocabulary_size: Infinity }, { clusters: [{ cluster_id: 0, size: 3, share: NaN }] }, { clusters: [{ cluster_id: 0, size: 2, share: .5 }, { cluster_id: 0, size: 1, share: .5 }] }, { clusters: [{ cluster_id: 0, size: 2, share: .5 }, { cluster_id: 1, size: 2, share: .5 }] }, { status: "queued" }])("rejects inconsistent numeric receipts %j", async change => {
        fetcher.mockResolvedValueOnce(reply({ ...responseClusterRun, ...change })); await expect(getResponseClusterRun("cluster-run-1")).rejects.toThrow("inconsistent response cluster receipt");
    });
    it.each([{ distance: NaN }, { distance: Infinity }, { distance: 2.1 }, { distance: -.1 }, { cluster_id: undefined }, { state: "unsupported" }, { exchange_index: -1 }, { artifact_sha256: "bad" }])("rejects invalid item measurements %j", async change => {
        fetcher.mockResolvedValueOnce(reply([{ ...responseClusterItem, ...change }])); await expect(listResponseClusterItems("run-1")).rejects.toThrow("inconsistent");
    });
    it("rejects foreign run/campaign identities and malformed history instead of treating them as empty", async () => {
        fetcher.mockResolvedValueOnce(reply({ ...responseClusterRun, run_id: "other" })).mockResolvedValueOnce(reply([{ ...responseClusterRun, campaign_id: "other" }])).mockResolvedValueOnce(reply({ items: [] }));
        await expect(getResponseClusterRun("cluster-run-1")).rejects.toThrow("inconsistent"); await expect(listResponseClusters("campaign-1")).rejects.toThrow("inconsistent"); await expect(listResponseClusters("campaign-1")).rejects.toThrow("inconsistent");
    });
    it.each([409, 422, 503])("preserves HTTP %s code and request ID without a repeat POST", async status => {
        fetcher.mockResolvedValueOnce(reply({ error: "CLUSTERING_REJECTED", message: "Calculation unavailable", request_id: "cluster-request" }, status)); await expect(createResponseClusters("campaign-1", {})).rejects.toMatchObject({ status, code: "CLUSTERING_REJECTED", requestId: "cluster-request" }); expect(fetcher).toHaveBeenCalledTimes(1);
    });
    it("retains only documented numerical and provenance fields", async () => {
        fetcher.mockResolvedValueOnce(reply({ ...responseClusterRun, bodies: "PRIVATE_BODY", vocabulary: ["PRIVATE_TERM"], clusters: responseClusterRun.clusters.map(group => ({ ...group, example: "PRIVATE_EXAMPLE" })) })).mockResolvedValueOnce(reply([{ ...responseClusterItem, body: "PRIVATE_BODY", url: "PRIVATE_URL" }]));
        const run = await getResponseClusterRun("cluster-run-1"), items = await listResponseClusterItems("cluster-run-1"); expect(JSON.stringify({ run, items })).not.toContain("PRIVATE_");
    });
});

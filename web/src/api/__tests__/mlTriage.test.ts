import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createMLTriageRun, getMLTriageModel, getMLTriageRun, listMLTriageItems, listMLTriageModels, listMLTriageRuns, trainMLTriage } from "@/api/mlTriage";
import { setAPIToken } from "@/api/access";
import { triageCampaignID, triageCoverageFixture, triageItemFixture, triageModelFixture, triageModelID, triageRunFixture, triageRunID, triageV2ModelFixture } from "@/test/ml-triage-fixtures";

const fetcher = vi.fn();
const respond = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value });
beforeEach(() => { fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); setAPIToken(""); });
afterEach(() => { vi.unstubAllGlobals(); setAPIToken(""); });

describe("ML triage public receipts", () => {
    it("reads frozen v1 models alongside v2 coverage without inventing old coverage", async () => {
        fetcher.mockResolvedValueOnce(respond([triageModelFixture, triageV2ModelFixture])); const models = await listMLTriageModels(triageCampaignID);
        expect(models[0]!.summary.feature_schema_version).toBe(1); expect(models[0]!.summary).not.toHaveProperty("feature_coverage"); expect(models[1]!.summary.feature_schema_version).toBe(2); expect(models[1]!.summary.feature_coverage).toEqual(triageCoverageFixture); expect(triageModelFixture.summary).not.toHaveProperty("feature_coverage");
    });
    it("projects only public coverage keys and preserves measured zero coverage", async () => {
        const coverage = { ...triageCoverageFixture, private: "PRIVATE_COVERAGE", train: { ...triageCoverageFixture.train, present: { ...triageCoverageFixture.train.present, private_tree: "PRIVATE_TREE" } } };
        fetcher.mockResolvedValueOnce(respond({ ...triageV2ModelFixture, summary: { ...triageV2ModelFixture.summary, feature_coverage: coverage } })); const result = await getMLTriageModel(triageV2ModelFixture.model_id);
        expect(result.summary.feature_coverage!.train.present.baseline_body_correlation).toBe(0); expect(JSON.stringify(result)).not.toContain("PRIVATE_");
    });
    it("accepts v1 and v2 predictions without changing missing or zero scores", async () => {
        fetcher.mockResolvedValueOnce(respond([triageItemFixture, { ...triageItemFixture, finding_id: "v2-finding", prediction: { ...triageItemFixture.prediction!, feature_schema_version: 2 } }])); const rows = await listMLTriageItems(triageRunID);
        expect(rows.map(row => row.prediction!.feature_schema_version)).toEqual([1, 2]); expect(rows[1]!.prediction!.classifier.false_positive_score).toBe(0); expect(rows[1]!.prediction!.ranker.priority_score).toBe(0);
    });
    it.each([
        null,
        { ...triageCoverageFixture, train: undefined },
        { ...triageCoverageFixture, train: { ...triageCoverageFixture.train, legacy_examples: 11 } },
        { ...triageCoverageFixture, train: { ...triageCoverageFixture.train, current_examples: -1 } },
        { ...triageCoverageFixture, train: { ...triageCoverageFixture.train, present: { ...triageCoverageFixture.train.present, mutation_type: 21 } } },
        { ...triageCoverageFixture, train: { ...triageCoverageFixture.train, present: { ...triageCoverageFixture.train.present, mutation_type: 0.5 } } },
        { ...triageCoverageFixture, train: { ...triageCoverageFixture.train, present: { ...triageCoverageFixture.train.present, mutation_type: undefined } } },
    ])("rejects malformed recorded coverage rather than presenting unknown as zero", async coverage => { fetcher.mockResolvedValueOnce(respond({ ...triageV2ModelFixture, summary: { ...triageV2ModelFixture.summary, feature_coverage: coverage } })); await expect(getMLTriageModel(triageV2ModelFixture.model_id)).rejects.toThrow("inconsistent"); });
    it.each([0, 3])("rejects unsupported feature schema %s in models and predictions", async version => {
        fetcher.mockResolvedValueOnce(respond({ ...triageModelFixture, summary: { ...triageModelFixture.summary, feature_schema_version: version } })).mockResolvedValueOnce(respond([{ ...triageItemFixture, prediction: { ...triageItemFixture.prediction!, feature_schema_version: version } }]));
        await expect(getMLTriageModel(triageModelID)).rejects.toThrow("inconsistent"); await expect(listMLTriageItems(triageRunID)).rejects.toThrow("inconsistent");
    });
    it("sends explicit zero seed, shared authorization and request cancellation without private model data", async () => {
        const controller = new AbortController(); setAPIToken("synthetic-token");
        fetcher.mockResolvedValueOnce(respond({ ...triageModelFixture, encoder: { secret: "PRIVATE_ENCODER" }, weights: [999], summary: { ...triageModelFixture.summary, forest: ["PRIVATE_TREE"] } }, 201));
        const input = { config: { seed: 0, trees: 8, max_depth: 2, rank_iterations: 20 } };
        const model = await trainMLTriage(triageCampaignID, input, controller.signal);
        const [url, init] = fetcher.mock.calls[0]!;
        expect(url).toBe(`/api/v1/campaigns/${triageCampaignID}/ml-triage/models`); expect(init.method).toBe("POST"); expect(init.signal).toBe(controller.signal);
        expect(new Headers(init.headers).get("Authorization")).toBe("Bearer synthetic-token"); expect(new Headers(init.headers).get("Content-Type")).toBe("application/json");
        expect(JSON.parse(init.body)).toEqual(input); expect(JSON.stringify(model)).not.toContain("PRIVATE_"); expect(model.summary.config.seed).toBe(0);
    });
    it("keeps omitted configuration omitted and accepts an insufficient-data receipt", async () => {
        const empty = { ...triageModelFixture, summary: { ...triageModelFixture.summary, state: "insufficient_data", classifier: { ...triageModelFixture.summary.classifier, state: "insufficient_data", validation: undefined, test: undefined }, ranker: { ...triageModelFixture.summary.ranker, state: "insufficient_data" } } };
        fetcher.mockResolvedValueOnce(respond(empty, 201)); expect((await trainMLTriage(triageCampaignID, {})).summary.state).toBe("insufficient_data"); expect(JSON.parse(fetcher.mock.calls[0]![1].body)).toEqual({});
    });
    it("reads lists with pagination and encodes public model/run identities", async () => {
        fetcher.mockResolvedValueOnce(respond([triageModelFixture])).mockResolvedValueOnce(respond([triageRunFixture])).mockResolvedValueOnce(respond({ ...triageModelFixture, model_id: "model/with?characters" })).mockResolvedValueOnce(respond({ ...triageRunFixture, run_id: "run/with?characters" }));
        await listMLTriageModels(triageCampaignID, 20); await listMLTriageRuns(triageCampaignID, 40); await getMLTriageModel("model/with?characters"); await getMLTriageRun("run/with?characters");
        expect(fetcher.mock.calls.map(([url]) => url)).toEqual([`/api/v1/campaigns/${triageCampaignID}/ml-triage/models?limit=20&offset=20`, `/api/v1/campaigns/${triageCampaignID}/ml-triage/runs?limit=20&offset=40`, "/api/v1/ml-triage/models/model%2Fwith%3Fcharacters", "/api/v1/ml-triage/runs/run%2Fwith%3Fcharacters"]);
    });
    it("preserves zero scores, group zero, noise -1 and false core flags", async () => {
        fetcher.mockResolvedValueOnce(respond([{ ...triageItemFixture, cluster_state: "clustered", cluster_id: 0, cluster_core: false }, { ...triageItemFixture, finding_id: "noise-finding", cluster_state: "noise", cluster_id: -1, cluster_core: false, training_member: false }]));
        const rows = await listMLTriageItems(triageRunID, 50); expect(rows[0]).toMatchObject({ cluster_id: 0, cluster_core: false, prediction: { classifier: { false_positive_score: 0 }, ranker: { priority_score: 0 } } }); expect(rows[1]).toMatchObject({ cluster_id: -1, cluster_core: false, training_member: false });
        expect(fetcher.mock.calls[0]![0]).toBe(`/api/v1/ml-triage/runs/${triageRunID}/items?limit=50&offset=50`);
    });
    it("retains independent classifier/ranker and clustering unavailable states", async () => {
        fetcher.mockResolvedValueOnce(respond({ ...triageRunFixture, clustering_state: "unavailable", clustering_reason: "EMBEDDINGS_DISABLED" }, 201));
        const result = await createMLTriageRun(triageCampaignID, { model_id: triageModelID, cluster: { epsilon: 0.2, min_samples: 3 } }); expect(result.clustering_state).toBe("unavailable");
        fetcher.mockResolvedValueOnce(respond([{ ...triageItemFixture, prediction: { ...triageItemFixture.prediction!, ranker: { state: "insufficient_data", reason_code: "TOO_FEW_PRIORITIES" } } }]));
        expect((await listMLTriageItems(triageRunID))[0]!.prediction?.ranker.priority_score).toBeUndefined();
    });
    it("retains error codes and request IDs and never retries a POST", async () => {
        fetcher.mockResolvedValueOnce(respond({ error: "ML_TRIAGE_BUSY", message: "Busy", request_id: "triage-request" }, 409));
        await expect(trainMLTriage(triageCampaignID, {})).rejects.toMatchObject({ code: "ML_TRIAGE_BUSY", requestId: "triage-request" }); expect(fetcher).toHaveBeenCalledTimes(1);
    });
    it.each([listMLTriageModels, listMLTriageRuns, listMLTriageItems])("maps empty-list 204 to an empty array", async read => { fetcher.mockResolvedValueOnce(respond(undefined, 204)); expect(await read(triageCampaignID)).toEqual([]); });
    it.each([
        { ...triageModelFixture, model_id: "foreign-model" },
        { ...triageModelFixture, summary: { ...triageModelFixture.summary, model_digest: "e".repeat(64) } },
        { ...triageModelFixture, summary: { ...triageModelFixture.summary, advisory: false } },
        { ...triageModelFixture, summary: { ...triageModelFixture.summary, classifier: { ...triageModelFixture.summary.classifier, test: { ...triageModelFixture.summary.classifier.test!, accuracy: NaN } } } },
    ])("rejects foreign, inconsistent or unsupported model receipts", async model => { fetcher.mockResolvedValueOnce(respond(model)); await expect(getMLTriageModel(triageModelID)).rejects.toThrow("inconsistent"); });
    it("rejects a run for another model or campaign", async () => {
        fetcher.mockResolvedValueOnce(respond({ ...triageRunFixture, model_id: "foreign" }, 201)); await expect(createMLTriageRun(triageCampaignID, { model_id: triageModelID })).rejects.toThrow("inconsistent");
        fetcher.mockResolvedValueOnce(respond([{ ...triageRunFixture, campaign_id: "foreign" }])); await expect(listMLTriageRuns(triageCampaignID)).rejects.toThrow();
    });
    it.each([
        [{ ...triageItemFixture, prediction: { ...triageItemFixture.prediction!, input_sha256: "f".repeat(64) } }],
        [{ ...triageItemFixture, cluster_state: "noise", cluster_id: 0 }],
        [{ ...triageItemFixture, rank: 0 }],
        [triageItemFixture, triageItemFixture],
    ])("rejects invalid item provenance and assignments instead of presenting scores", async (...items) => { fetcher.mockResolvedValueOnce(respond(items)); await expect(listMLTriageItems(triageRunID)).rejects.toThrow("inconsistent"); });
});

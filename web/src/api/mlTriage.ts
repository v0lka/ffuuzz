import { API_BASE, apiFetch, ApiClientError, parseApiErrorResponse } from "./client";
import type {
    MLClassificationMetrics,
    MLRankingMetrics,
    MLTriageDatasetCounts,
    MLTriageFeatureCoverage,
    MLTriageModelRecord,
    MLTriagePrediction,
    MLTriageRun,
    MLTriageRunInput,
    MLTriageRunItem,
    MLTriageSplitCounts,
    MLTriageSplitFeatureCoverage,
    MLTriageTrainingInput,
} from "@/types/mlTriage";
import { additionalFeatureNames } from "@/types/features";
import { readMLTriageItems, readMLTriageModel, readMLTriageRun } from "./mlTriageSchemas";

const integer = (value: number, min = 0, max = Number.MAX_SAFE_INTEGER) =>
    Number.isSafeInteger(value) && value >= min && value <= max;
const digest = (value: string) => typeof value === "string" && /^[a-f\d]{64}$/i.test(value);
const text = (value: unknown) => typeof value === "string" && value.length > 0;
const strings = (value: unknown): value is string[] => Array.isArray(value) && value.every(text);
const invalid = () =>
    new Error(
        "The server returned an inconsistent ML triage receipt. Refresh saved models and runs before launching another calculation.",
    );
const optionalText = (...values: unknown[]) =>
    values.every((value) => value === undefined || typeof value === "string");
const supportedFeatureSchema = (version: number) => version === 1 || version === 2;

// Abort cancels this request; it does not prove that the server saved no receipt.
async function request(path: string, signal?: AbortSignal, input?: unknown): Promise<unknown> {
    const response = await apiFetch(API_BASE + path, {
        method: input === undefined ? "GET" : "POST",
        signal,
        ...(input === undefined
            ? {}
            : { headers: { "Content-Type": "application/json" }, body: JSON.stringify(input) }),
    });
    if (!response.ok) throw new ApiClientError(response.status, await parseApiErrorResponse(response));
    return response.status === 204 ? undefined : response.json();
}
function classification(value?: MLClassificationMetrics) {
    if (value === undefined) return;
    if (
        !value ||
        ![
            value.examples,
            value.groups,
            value.true_positive,
            value.false_positive,
            value.true_negative,
            value.false_negative,
        ].every((n) => integer(n)) ||
        ![
            value.accuracy,
            value.balanced_accuracy,
            value.recall,
            value.f1,
            value.auroc,
            value.average_precision,
            value.brier,
        ].every(Number.isFinite) ||
        (value.precision !== undefined && !Number.isFinite(value.precision))
    )
        throw invalid();
    const {
        examples,
        groups,
        true_positive,
        false_positive,
        true_negative,
        false_negative,
        accuracy,
        balanced_accuracy,
        precision,
        recall,
        f1,
        auroc,
        average_precision,
        brier,
    } = value;
    return {
        examples,
        groups,
        true_positive,
        false_positive,
        true_negative,
        false_negative,
        accuracy,
        balanced_accuracy,
        precision,
        recall,
        f1,
        auroc,
        average_precision,
        brier,
    };
}
function ranking(value?: MLRankingMetrics) {
    if (value === undefined) return;
    if (
        !value ||
        ![value.examples, value.groups, value.comparable_pairs].every((n) => integer(n)) ||
        ![value.ndcg_at_10, value.pairwise_accuracy, value.baseline_ndcg_at_10, value.baseline_pairwise_accuracy].every(
            Number.isFinite,
        )
    )
        throw invalid();
    const {
        examples,
        groups,
        comparable_pairs,
        ndcg_at_10,
        pairwise_accuracy,
        baseline_ndcg_at_10,
        baseline_pairwise_accuracy,
    } = value;
    return {
        examples,
        groups,
        comparable_pairs,
        ndcg_at_10,
        pairwise_accuracy,
        baseline_ndcg_at_10,
        baseline_pairwise_accuracy,
    };
}
function split(value: MLTriageSplitCounts) {
    if (
        !value ||
        ![
            value.examples,
            value.groups,
            value.true_positive,
            value.false_positive,
            value.true_positive_groups,
            value.false_positive_groups,
            value.priority_examples,
            value.priority_groups,
            value.priority_levels,
        ].every((n) => integer(n))
    )
        throw invalid();
    const {
        examples,
        groups,
        true_positive,
        false_positive,
        true_positive_groups,
        false_positive_groups,
        priority_examples,
        priority_groups,
        priority_levels,
    } = value;
    return {
        examples,
        groups,
        true_positive,
        false_positive,
        true_positive_groups,
        false_positive_groups,
        priority_examples,
        priority_groups,
        priority_levels,
    };
}
// Missing legacy coverage stays absent; only server-counted observations are kept.
function featureCoverage(
    value: MLTriageFeatureCoverage | undefined,
    samples: MLTriageDatasetCounts,
): MLTriageFeatureCoverage | undefined {
    if (value === undefined) return;
    if (!value || typeof value !== "object" || Array.isArray(value)) throw invalid();
    function part(row: MLTriageSplitFeatureCoverage, total: number): MLTriageSplitFeatureCoverage {
        if (
            !row ||
            !integer(row.legacy_examples, 0, total) ||
            !integer(row.current_examples, 0, total) ||
            row.legacy_examples + row.current_examples !== total ||
            !row.present ||
            typeof row.present !== "object" ||
            Array.isArray(row.present) ||
            additionalFeatureNames.some((name) => !integer(row.present[name], 0, total))
        )
            throw invalid();
        return {
            legacy_examples: row.legacy_examples,
            current_examples: row.current_examples,
            present: Object.fromEntries(
                additionalFeatureNames.map((name) => [name, row.present[name]]),
            ) as MLTriageSplitFeatureCoverage["present"],
        };
    }
    return {
        train: part(value.train, samples.train.examples),
        validation: part(value.validation, samples.validation.examples),
        test: part(value.test, samples.test.examples),
    };
}
function model(value: unknown): MLTriageModelRecord {
    let row: MLTriageModelRecord;
    try {
        row = readMLTriageModel(value);
    } catch {
        throw invalid();
    }
    const s = row?.summary,
        c = s?.classifier,
        r = s?.ranker,
        config = s?.config,
        samples = s?.samples;
    if (
        !row ||
        !text(row.model_id) ||
        !text(row.campaign_id) ||
        !Number.isFinite(Date.parse(row.created_at)) ||
        !digest(row.model_digest) ||
        !strings(row.training_campaign_ids) ||
        !s ||
        s.schema_version !== 1 ||
        !supportedFeatureSchema(s.feature_schema_version) ||
        s.advisory !== true ||
        !text(s.state) ||
        !text(s.algorithm_version) ||
        !text(s.label_source) ||
        !digest(s.dataset_sha256) ||
        s.model_digest !== row.model_digest ||
        !strings(s.limitations) ||
        !config ||
        !integer(config.seed, 0, 2147483647) ||
        !integer(config.trees, 8, 32) ||
        !integer(config.max_depth, 2, 6) ||
        !integer(config.rank_iterations, 20, 200) ||
        !samples ||
        !integer(samples.input_examples) ||
        !integer(samples.duplicates_removed) ||
        !c ||
        !text(c.state) ||
        !text(c.algorithm_version) ||
        !integer(c.train_samples) ||
        !r ||
        !text(r.state) ||
        !text(r.algorithm_version) ||
        !integer(r.train_samples) ||
        !integer(r.train_pairs) ||
        !optionalText(c.reason_code, r.reason_code)
    )
        throw invalid();
    const counts = {
        input_examples: samples.input_examples,
        duplicates_removed: samples.duplicates_removed,
        train: split(samples.train),
        validation: split(samples.validation),
        test: split(samples.test),
    };
    const coverage = featureCoverage(s.feature_coverage, counts);
    return {
        model_id: row.model_id,
        campaign_id: row.campaign_id,
        created_at: row.created_at,
        model_digest: row.model_digest,
        training_campaign_ids: [...row.training_campaign_ids],
        summary: {
            schema_version: s.schema_version,
            feature_schema_version: s.feature_schema_version,
            algorithm_version: s.algorithm_version,
            state: s.state,
            advisory: true,
            label_source: s.label_source,
            dataset_sha256: s.dataset_sha256,
            model_digest: s.model_digest,
            config: {
                seed: config.seed,
                trees: config.trees,
                max_depth: config.max_depth,
                rank_iterations: config.rank_iterations,
            },
            samples: counts,
            ...(coverage ? { feature_coverage: coverage } : {}),
            classifier: {
                state: c.state,
                reason_code: c.reason_code,
                algorithm_version: c.algorithm_version,
                train_samples: c.train_samples,
                validation: classification(c.validation),
                test: classification(c.test),
                validation_baseline: classification(c.validation_baseline),
                test_baseline: classification(c.test_baseline),
            },
            ranker: {
                state: r.state,
                reason_code: r.reason_code,
                algorithm_version: r.algorithm_version,
                train_samples: r.train_samples,
                train_pairs: r.train_pairs,
                validation: ranking(r.validation),
                test: ranking(r.test),
            },
            limitations: [...s.limitations],
        },
    };
}
function run(value: unknown): MLTriageRun {
    let row: MLTriageRun;
    try {
        row = readMLTriageRun(value);
    } catch {
        throw invalid();
    }
    if (
        !row ||
        !text(row.run_id) ||
        !text(row.campaign_id) ||
        !text(row.model_id) ||
        !digest(row.model_digest) ||
        !Number.isFinite(Date.parse(row.created_at)) ||
        row.advisory !== true ||
        !integer(row.selected, 0, 200) ||
        !integer(row.scored, 0, row.selected) ||
        !integer(row.excluded, 0, row.selected) ||
        row.scored + row.excluded !== row.selected ||
        !text(row.status) ||
        !digest(row.input_sha256) ||
        !text(row.clustering_state) ||
        !optionalText(row.clustering_reason) ||
        !strings(row.limitations)
    )
        throw invalid();
    const i = row.clustering_identity,
        c = row.clustering,
        config = row.cluster_config;
    if (
        (i && (!text(i.model) || !text(i.model_digest) || !integer(i.dimension, 1))) ||
        (row.clustering_input_sha256 !== undefined && !digest(row.clustering_input_sha256)) ||
        (row.clustering_finding_ids !== undefined &&
            (!strings(row.clustering_finding_ids) ||
                row.clustering_finding_ids.length > 200 ||
                new Set(row.clustering_finding_ids).size !== row.clustering_finding_ids.length)) ||
        (config &&
            (!Number.isFinite(config.epsilon) ||
                config.epsilon <= 0 ||
                config.epsilon > 1 ||
                !integer(config.min_samples, 2, 200)))
    )
        throw invalid();
    if (
        c &&
        (!integer(c.schema_version, 1) ||
            !text(c.algorithm_version) ||
            !text(c.state) ||
            !optionalText(c.reason_code) ||
            !Number.isFinite(c.epsilon) ||
            !integer(c.min_samples, 2, 200) ||
            !integer(c.dimension) ||
            !integer(c.clusters, 0, 200) ||
            !integer(c.noise, 0, 200) ||
            (c.assignments !== null &&
                (!Array.isArray(c.assignments) || !c.assignments.every((n) => integer(n, -1, 199)))) ||
            (c.core !== null && (!Array.isArray(c.core) || !c.core.every((n) => typeof n === "boolean"))) ||
            (c.sizes !== null && (!Array.isArray(c.sizes) || !c.sizes.every((n) => integer(n, 0, 200)))))
    )
        throw invalid();
    return {
        run_id: row.run_id,
        campaign_id: row.campaign_id,
        model_id: row.model_id,
        model_digest: row.model_digest,
        created_at: row.created_at,
        advisory: true,
        selected: row.selected,
        scored: row.scored,
        excluded: row.excluded,
        status: row.status,
        input_sha256: row.input_sha256,
        clustering_state: row.clustering_state,
        clustering_reason: row.clustering_reason,
        clustering_input_sha256: row.clustering_input_sha256,
        ...(row.clustering_finding_ids ? { clustering_finding_ids: [...row.clustering_finding_ids] } : {}),
        ...(i ? { clustering_identity: { model: i.model, model_digest: i.model_digest, dimension: i.dimension } } : {}),
        ...(c
            ? {
                  clustering: {
                      schema_version: c.schema_version,
                      algorithm_version: c.algorithm_version,
                      state: c.state,
                      reason_code: c.reason_code,
                      epsilon: c.epsilon,
                      min_samples: c.min_samples,
                      dimension: c.dimension,
                      assignments: c.assignments && [...c.assignments],
                      core: c.core && [...c.core],
                      sizes: c.sizes && [...c.sizes],
                      clusters: c.clusters,
                      noise: c.noise,
                  },
              }
            : {}),
        ...(config ? { cluster_config: { epsilon: config.epsilon, min_samples: config.min_samples } } : {}),
        limitations: [...row.limitations],
    };
}
function prediction(row?: MLTriagePrediction): MLTriagePrediction | undefined {
    if (row === undefined) return;
    const c = row?.classifier,
        r = row?.ranker;
    if (
        !row ||
        row.schema_version !== 1 ||
        !supportedFeatureSchema(row.feature_schema_version) ||
        row.advisory !== true ||
        !digest(row.model_digest) ||
        !digest(row.input_sha256) ||
        !strings(row.limitations) ||
        !c ||
        !text(c.state) ||
        !r ||
        !text(r.state) ||
        !optionalText(c.reason_code, c.predicted_label, r.reason_code) ||
        (c.false_positive_score !== undefined && !Number.isFinite(c.false_positive_score)) ||
        (r.priority_score !== undefined && !Number.isFinite(r.priority_score))
    )
        throw invalid();
    return {
        schema_version: row.schema_version,
        feature_schema_version: row.feature_schema_version,
        advisory: true,
        model_digest: row.model_digest,
        input_sha256: row.input_sha256,
        classifier: {
            state: c.state,
            reason_code: c.reason_code,
            false_positive_score: c.false_positive_score,
            predicted_label: c.predicted_label,
        },
        ranker: { state: r.state, reason_code: r.reason_code, priority_score: r.priority_score },
        limitations: [...row.limitations],
    };
}
async function list<T>(path: string, convert: (row: unknown) => T, signal?: AbortSignal): Promise<T[]> {
    const rows = await request(path, signal);
    if (rows === undefined) return [];
    if (!Array.isArray(rows) || rows.length > 20) throw invalid();
    return rows.map(convert);
}
export async function trainMLTriage(campaignId: string, input: MLTriageTrainingInput, signal?: AbortSignal) {
    const row = model(await request(`/campaigns/${encodeURIComponent(campaignId)}/ml-triage/models`, signal, input));
    if (row.campaign_id !== campaignId) throw invalid();
    return row;
}
export const listMLTriageModels = (id: string, offset = 0, signal?: AbortSignal) =>
    list<MLTriageModelRecord>(
        `/campaigns/${encodeURIComponent(id)}/ml-triage/models?limit=20&offset=${offset}`,
        (row) => {
            const result = model(row);
            if (result.campaign_id !== id) throw invalid();
            return result;
        },
        signal,
    );
export async function getMLTriageModel(id: string, signal?: AbortSignal) {
    const row = model(await request(`/ml-triage/models/${encodeURIComponent(id)}`, signal));
    if (row.model_id !== id) throw invalid();
    return row;
}
export async function createMLTriageRun(campaignId: string, input: MLTriageRunInput, signal?: AbortSignal) {
    const row = run(await request(`/campaigns/${encodeURIComponent(campaignId)}/ml-triage/runs`, signal, input));
    if (row.campaign_id !== campaignId || row.model_id !== input.model_id) throw invalid();
    return row;
}
export const listMLTriageRuns = (id: string, offset = 0, signal?: AbortSignal) =>
    list<MLTriageRun>(
        `/campaigns/${encodeURIComponent(id)}/ml-triage/runs?limit=20&offset=${offset}`,
        (row) => {
            const result = run(row);
            if (result.campaign_id !== id) throw invalid();
            return result;
        },
        signal,
    );
export async function getMLTriageRun(id: string, signal?: AbortSignal) {
    const row = run(await request(`/ml-triage/runs/${encodeURIComponent(id)}`, signal));
    if (row.run_id !== id) throw invalid();
    return row;
}
export async function listMLTriageItems(id: string, offset = 0, signal?: AbortSignal): Promise<MLTriageRunItem[]> {
    const value = await request(`/ml-triage/runs/${encodeURIComponent(id)}/items?limit=50&offset=${offset}`, signal);
    if (value === undefined) return [];
    let rows: MLTriageRunItem[];
    try {
        rows = readMLTriageItems(value);
    } catch {
        throw invalid();
    }
    if (!Array.isArray(rows) || rows.length > 50 || new Set(rows.map((row) => row?.finding_id)).size !== rows.length)
        throw invalid();
    return rows.map((row) => {
        if (
            !row ||
            !text(row.finding_id) ||
            !text(row.state) ||
            !text(row.cluster_state) ||
            typeof row.training_member !== "boolean" ||
            !optionalText(row.reason_code, row.cluster_reason) ||
            (row.input_sha256 !== undefined && !digest(row.input_sha256)) ||
            (row.rank !== undefined && !integer(row.rank, 1, 200)) ||
            (row.cluster_id !== undefined && !integer(row.cluster_id, -1, 199)) ||
            (row.cluster_core !== undefined && typeof row.cluster_core !== "boolean")
        )
            throw invalid();
        const p = prediction(row.prediction);
        if (
            (p && p.input_sha256 !== row.input_sha256) ||
            (row.cluster_state === "noise" && row.cluster_id !== -1) ||
            (row.cluster_state === "clustered" && !integer(row.cluster_id!, 0, 199))
        )
            throw invalid();
        return {
            finding_id: row.finding_id,
            input_sha256: row.input_sha256,
            state: row.state,
            reason_code: row.reason_code,
            prediction: p,
            cluster_id: row.cluster_id,
            cluster_core: row.cluster_core,
            cluster_state: row.cluster_state,
            cluster_reason: row.cluster_reason,
            training_member: row.training_member,
            rank: row.rank,
        };
    });
}

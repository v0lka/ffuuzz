import { API_BASE, get, post } from "./client";
import type { ResponseClusterInput, ResponseClusterItem, ResponseClusterRun } from "@/types/responseClusters";
import {
    array,
    boolean,
    decoder,
    fields,
    finite,
    integer as count,
    nonempty,
    object,
    oneOf,
    optional,
    text as string,
    timestamp,
} from "./validation";

const readRun = decoder<ResponseClusterRun>(
    "response cluster run",
    object({
        ...fields("run_id campaign_id algorithm_version tokenizer_version source_kind input_sha256", nonempty),
        schema_version: count,
        ...fields(
            "seed requested_clusters effective_clusters iterations selected clustered excluded vocabulary_size",
            count,
        ),
        status: oneOf("completed", "insufficient_data"),
        created_at: timestamp,
        vocabulary_limited: boolean,
        limitations: array(string),
        clusters: array(object({ cluster_id: count, size: count, share: finite })),
        limits: optional(
            object(
                fields(
                    "max_findings max_body_bytes max_artifact_bytes max_read_bytes max_terms max_tokens_per_body max_iterations timeout_seconds",
                    count,
                ),
            ),
        ),
    }),
);
const readItemsShape = decoder<ResponseClusterItem[]>(
    "response cluster items",
    array(
        object({
            finding_id: nonempty,
            state: oneOf("clustered", "missing", "unsupported", "truncated", "insufficient_data", "unavailable"),
            ...fields("reason_code artifact_id artifact_sha256 source", optional(string)),
            ...fields("exchange_index captured_bytes cluster_id", optional(count)),
            distance: optional(finite),
        }),
    ),
);

const integer = (value: number, min = 0, max = Number.MAX_SAFE_INTEGER) =>
    Number.isSafeInteger(value) && value >= min && value <= max;
const digest = (value: string) => typeof value === "string" && /^[a-f\d]{64}$/i.test(value);
const text = (value: unknown) => typeof value === "string" && value.length > 0;
const invalid = () =>
    new Error(
        "The server returned an inconsistent response cluster receipt. Refresh saved runs before creating another run.",
    );
// Malformed item shapes use the same recovery guidance as inconsistent counters.
const readItems = (value: unknown): ResponseClusterItem[] => {
    try {
        return readItemsShape(value);
    } catch {
        throw invalid();
    }
};

// Validate numeric receipts before presenting a successful saved result.
function receipt(input: unknown): ResponseClusterRun {
    let row: ResponseClusterRun;
    try {
        row = readRun(input);
    } catch {
        throw invalid();
    }
    if (
        !row ||
        !text(row.run_id) ||
        !text(row.campaign_id) ||
        !integer(row.schema_version, 1) ||
        !text(row.algorithm_version) ||
        !text(row.tokenizer_version) ||
        row.source_kind !== "finding_artifact_matched_responses" ||
        !integer(row.seed, 0, 2147483647) ||
        !integer(row.requested_clusters, 2, 8) ||
        !integer(row.effective_clusters, 0, row.requested_clusters) ||
        !integer(row.iterations, 0, 16) ||
        !["completed", "insufficient_data"].includes(row.status) ||
        !Number.isFinite(Date.parse(row.created_at)) ||
        !digest(row.input_sha256) ||
        !integer(row.selected, 0, 200) ||
        !integer(row.clustered, 0, row.selected) ||
        !integer(row.excluded, 0, row.selected) ||
        row.selected !== row.clustered + row.excluded ||
        !integer(row.vocabulary_size, 0, 1024) ||
        typeof row.vocabulary_limited !== "boolean" ||
        !Array.isArray(row.limitations) ||
        !row.limitations.every(text) ||
        !Array.isArray(row.clusters) ||
        row.clusters.length !== row.effective_clusters
    )
        throw invalid();
    const groups = row.clusters;
    if (
        groups.some(
            (group) =>
                !group ||
                !integer(group.cluster_id) ||
                !integer(group.size, 1, row.clustered) ||
                !Number.isFinite(group.share) ||
                group.share < 0 ||
                group.share > 1 ||
                Math.abs(group.share - group.size / row.clustered) > 1e-8,
        ) ||
        new Set(groups.map((group) => group.cluster_id)).size !== groups.length ||
        groups.reduce((sum, group) => sum + group.size, 0) !== row.clustered
    )
        throw invalid();
    if (
        row.status === "completed"
            ? row.clustered < 3 || row.effective_clusters < 2
            : row.clustered !== 0 || row.effective_clusters !== 0
    )
        throw invalid();
    const limitKeys = [
        "max_findings",
        "max_body_bytes",
        "max_artifact_bytes",
        "max_read_bytes",
        "max_terms",
        "max_tokens_per_body",
        "max_iterations",
        "timeout_seconds",
    ] as const;
    if (row.limits !== undefined && (!row.limits || limitKeys.some((key) => !integer(row.limits![key]))))
        throw invalid();
    const {
        run_id,
        campaign_id,
        schema_version,
        algorithm_version,
        tokenizer_version,
        source_kind,
        seed,
        requested_clusters,
        effective_clusters,
        iterations,
        status,
        created_at,
        input_sha256,
        selected,
        clustered,
        excluded,
        vocabulary_size,
        vocabulary_limited,
        limitations,
        limits,
    } = row;
    return {
        run_id,
        campaign_id,
        schema_version,
        algorithm_version,
        tokenizer_version,
        source_kind,
        seed,
        requested_clusters,
        effective_clusters,
        iterations,
        status,
        created_at,
        input_sha256,
        selected,
        clustered,
        excluded,
        vocabulary_size,
        vocabulary_limited,
        limitations: [...limitations],
        clusters: groups.map(({ cluster_id, size, share }) => ({ cluster_id, size, share })),
        ...(limits
            ? {
                  limits: {
                      max_findings: limits.max_findings,
                      max_body_bytes: limits.max_body_bytes,
                      max_artifact_bytes: limits.max_artifact_bytes,
                      max_read_bytes: limits.max_read_bytes,
                      max_terms: limits.max_terms,
                      max_tokens_per_body: limits.max_tokens_per_body,
                      max_iterations: limits.max_iterations,
                      timeout_seconds: limits.timeout_seconds,
                  },
              }
            : {}),
    };
}
export async function createResponseClusters(campaignId: string, input: ResponseClusterInput) {
    const run = await post(`${API_BASE}/campaigns/${encodeURIComponent(campaignId)}/response-clusters`, input, receipt);
    if (run.campaign_id !== campaignId) throw invalid();
    return run;
}
export async function listResponseClusters(
    campaignId: string,
    offset = 0,
    signal?: AbortSignal,
): Promise<ResponseClusterRun[]> {
    const rows = await get(
        `${API_BASE}/campaigns/${encodeURIComponent(campaignId)}/response-clusters`,
        { limit: 20, offset },
        signal,
    );
    if (rows === undefined) return [];
    if (!Array.isArray(rows) || rows.length > 20) throw invalid();
    return rows.map((row) => {
        const run = receipt(row);
        if (run.campaign_id !== campaignId) throw invalid();
        return run;
    });
}
export async function getResponseClusterRun(id: string, signal?: AbortSignal) {
    const run = receipt(await get(`${API_BASE}/response-clusters/${encodeURIComponent(id)}`, undefined, signal));
    if (run.run_id !== id) throw invalid();
    return run;
}

// Retain only the public item fields, including legitimate zero-valued assignments.
export async function listResponseClusterItems(
    id: string,
    offset = 0,
    signal?: AbortSignal,
): Promise<ResponseClusterItem[]> {
    // Preserve empty HTTP pages while retaining the saved item's strict JSON checks.
    const rows = await get(
        `${API_BASE}/response-clusters/${encodeURIComponent(id)}/items`,
        { limit: 50, offset },
        signal,
        (value) => readItems(value === undefined ? [] : value),
    );
    if (rows === undefined) return [];
    if (!Array.isArray(rows) || rows.length > 50 || new Set(rows.map((row) => row?.finding_id)).size !== rows.length)
        throw invalid();
    const states = ["clustered", "missing", "unsupported", "truncated", "insufficient_data", "unavailable"];
    return rows.map((row) => {
        if (
            !row ||
            !text(row.finding_id) ||
            !states.includes(row.state) ||
            [row.reason_code, row.artifact_id, row.source].some(
                (value) => value !== undefined && typeof value !== "string",
            ) ||
            (row.cluster_id !== undefined && !integer(row.cluster_id)) ||
            (row.distance !== undefined && (!Number.isFinite(row.distance) || row.distance < 0 || row.distance > 2)) ||
            (row.state === "clustered" && (row.cluster_id === undefined || row.distance === undefined)) ||
            (row.state !== "clustered" && (row.cluster_id !== undefined || row.distance !== undefined)) ||
            (row.exchange_index !== undefined && !integer(row.exchange_index)) ||
            (row.captured_bytes !== undefined && !integer(row.captured_bytes)) ||
            (row.artifact_sha256 !== undefined && !digest(row.artifact_sha256))
        )
            throw invalid();
        const {
            finding_id,
            state,
            reason_code,
            artifact_id,
            artifact_sha256,
            source,
            exchange_index,
            captured_bytes,
            cluster_id,
            distance,
        } = row;
        return {
            finding_id,
            state,
            reason_code,
            artifact_id,
            artifact_sha256,
            source,
            exchange_index,
            captured_bytes,
            cluster_id,
            distance,
        };
    });
}

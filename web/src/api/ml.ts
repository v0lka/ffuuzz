import { API_BASE, get } from "./client";
import type { MLCapabilities } from "@/types/ml";
import { boolean, decoder, fields, integer as count, object, oneOf, optional, text as string } from "./validation";

const readCapabilities = decoder<MLCapabilities>(
    "ML availability metadata",
    object({
        schema_version: oneOf(1),
        advisory: oneOf(true),
        paused: optional(boolean),
        reason_code: optional(string),
        isolation_forest: object({
            available: boolean,
            algorithm_version: string,
            ...fields("feature_schema_version min_samples max_samples trees subsample", count),
        }),
        embeddings: object({
            provider: string,
            enabled: boolean,
            available: boolean,
            state: oneOf("disabled", "ready", "unavailable", "paused"),
            ...fields("reason_code model model_digest", optional(string)),
            dimension: optional(count),
        }),
        limits: object(
            fields("max_body_bytes max_batch max_cache_entries fit_timeout_seconds provider_timeout_seconds", count),
        ),
    }),
);

// Paused metadata is inert and may contain zero-valued legacy capability fields.
export async function getMLCapabilities(signal?: AbortSignal): Promise<MLCapabilities> {
    const c = await get(`${API_BASE}/ml/capabilities`, undefined, signal, (value) => {
        try {
            return readCapabilities(value);
        } catch {
            throw new Error("The server returned inconsistent ML availability metadata.");
        }
    });
    const integer = (n: unknown, min = 0, max = Number.MAX_SAFE_INTEGER) =>
        typeof n === "number" && Number.isSafeInteger(n) && n >= min && n <= max;
    const text = (s: unknown) => typeof s === "string" && s.trim().length > 0;
    const invalid = () => new Error("The server returned inconsistent ML availability metadata.");
    if (
        !c ||
        c.schema_version !== 1 ||
        c.advisory !== true ||
        (c.paused !== undefined && typeof c.paused !== "boolean") ||
        (c.reason_code !== undefined && !text(c.reason_code))
    )
        throw invalid();
    const f = c.isolation_forest,
        e = c.embeddings,
        l = c.limits;
    const paused = c.paused === true,
        minimum = paused ? 0 : 1;
    const forest =
        f &&
        typeof f.available === "boolean" &&
        (paused ? typeof f.algorithm_version === "string" : text(f.algorithm_version)) &&
        integer(f.feature_schema_version, minimum) &&
        integer(f.min_samples, minimum) &&
        integer(f.max_samples, f.min_samples) &&
        integer(f.trees, minimum) &&
        integer(f.subsample, minimum);
    // Provider names are informational; flags and model identity establish readiness.
    const embeddingState = paused
        ? e.state === "paused" && !e.enabled && !e.available
        : (e.state === "disabled" && !e.enabled && !e.available) ||
          (e.state === "unavailable" && e.enabled && !e.available) ||
          (e.state === "ready" && e.enabled && e.available);
    const embeddings =
        e &&
        typeof e.provider === "string" &&
        typeof e.enabled === "boolean" &&
        typeof e.available === "boolean" &&
        embeddingState &&
        (e.state !== "ready" || (text(e.model) && text(e.model_digest) && integer(e.dimension, 32, 4096))) &&
        [e.reason_code, e.model, e.model_digest].every((s) => s === undefined || text(s)) &&
        (e.dimension === undefined || integer(e.dimension, 32, 4096));
    // Only disabled or paused embeddings can have no effective provider timeout.
    const limits =
        l &&
        Object.values(l).every((n) => integer(n)) &&
        [l.max_body_bytes, l.max_batch, l.max_cache_entries, l.fit_timeout_seconds].every((n) => integer(n, minimum)) &&
        integer(l.provider_timeout_seconds, paused || !e.enabled ? 0 : 1);
    if (
        !forest ||
        !embeddings ||
        !limits ||
        (paused &&
            (c.reason_code !== "ML_PAUSED" || f.available || e.available || e.enabled || e.reason_code !== "ML_PAUSED"))
    )
        throw invalid();
    return {
        schema_version: 1,
        advisory: true,
        ...(c.paused !== undefined ? { paused: c.paused } : {}),
        ...(c.reason_code ? { reason_code: c.reason_code } : {}),
        isolation_forest: {
            available: f.available,
            algorithm_version: f.algorithm_version,
            feature_schema_version: f.feature_schema_version,
            min_samples: f.min_samples,
            max_samples: f.max_samples,
            trees: f.trees,
            subsample: f.subsample,
        },
        embeddings: {
            provider: e.provider,
            enabled: e.enabled,
            available: e.available,
            state: e.state,
            reason_code: e.reason_code,
            model: e.model,
            model_digest: e.model_digest,
            dimension: e.dimension,
        },
        limits: {
            max_body_bytes: l.max_body_bytes,
            max_batch: l.max_batch,
            max_cache_entries: l.max_cache_entries,
            fit_timeout_seconds: l.fit_timeout_seconds,
            provider_timeout_seconds: l.provider_timeout_seconds,
        },
    };
}

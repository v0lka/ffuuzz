import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { getMLCapabilities } from "@/api/ml";
import { setAPIToken } from "@/api/access";
import { mlCapabilities } from "@/test/ml-fixtures";
import type { MLCapabilities } from "@/types/ml";

const fetcher = vi.fn(); const reply = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });

// Match the backend's disabled wire descriptor independently of historical provider fixtures.
const disabledCapabilities: MLCapabilities = {
    schema_version: 1, advisory: true,
    isolation_forest: { available: true, algorithm_version: "iforest-v1", feature_schema_version: 1, min_samples: 32, max_samples: 128, trees: 64, subsample: 64 },
    embeddings: { provider: "", enabled: false, available: false, state: "disabled" },
    limits: { max_body_bytes: 8192, max_batch: 16, max_cache_entries: 32, fit_timeout_seconds: 30, provider_timeout_seconds: 0 },
};
const unavailableCapabilities: MLCapabilities = {
    ...disabledCapabilities,
    embeddings: { provider: "", enabled: true, available: false, state: "unavailable", reason_code: "EMBEDDINGS_CONFIG_INVALID" },
    limits: { ...disabledCapabilities.limits, provider_timeout_seconds: 10 },
};
function readyCapabilities(provider = ""): MLCapabilities {
    return {
        ...disabledCapabilities,
        embeddings: { provider, enabled: true, available: true, state: "ready", model: "generic/model-v1", model_digest: "d".repeat(64), dimension: 384 },
        limits: { ...disabledCapabilities.limits, provider_timeout_seconds: 10 },
    };
}
beforeEach(() => { fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => { setAPIToken(""); vi.unstubAllGlobals(); });
describe("ML capability transport", () => {
    it("accepts inert paused metadata with empty provider and zero-valued descriptors", async () => {
        const paused = { schema_version: 1, advisory: true, paused: true, reason_code: "ML_PAUSED", isolation_forest: { available: false, algorithm_version: "", feature_schema_version: 0, min_samples: 0, max_samples: 0, trees: 0, subsample: 0 }, embeddings: { provider: "", enabled: false, available: false, state: "paused", reason_code: "ML_PAUSED" }, limits: { max_body_bytes: 0, max_batch: 0, max_cache_entries: 0, fit_timeout_seconds: 0, provider_timeout_seconds: 0 } };
        fetcher.mockResolvedValueOnce(reply(paused));
        expect(await getMLCapabilities()).toEqual(paused); expect(fetcher).toHaveBeenCalledOnce();
    });
    it.each([{ isolation_forest: { ...mlCapabilities.isolation_forest, available: true } }, { embeddings: { ...mlCapabilities.embeddings, state: "paused", enabled: true, available: false, reason_code: "ML_PAUSED" } }])("rejects a contradictory paused descriptor %j", change => {
        fetcher.mockResolvedValueOnce(reply({ ...mlCapabilities, paused: true, reason_code: "ML_PAUSED", embeddings: { provider: "", enabled: false, available: false, state: "paused", reason_code: "ML_PAUSED" }, ...change }));
        return expect(getMLCapabilities()).rejects.toThrow("inconsistent ML");
    });
    it("makes one authenticated GET and retains only public capability fields", async () => {
        setAPIToken("test-ml-token"); fetcher.mockResolvedValueOnce(reply({ ...mlCapabilities, base_url: "PRIVATE_URL", embeddings: { ...mlCapabilities.embeddings, token: "PRIVATE_TOKEN", vectors: ["PRIVATE_VECTOR"] } }));
        const result = await getMLCapabilities(); expect(result).toEqual(mlCapabilities); expect(JSON.stringify(result)).not.toContain("PRIVATE");
        expect(fetcher).toHaveBeenCalledTimes(1); expect(fetcher.mock.calls[0]![0]).toBe("/api/v1/ml/capabilities"); const init = fetcher.mock.calls[0]![1]; expect(init.method).toBe("GET"); expect(init.body).toBeUndefined(); expect(new Headers(init.headers).get("Authorization")).toBe("Bearer test-ml-token");
    });
    it.each(["disabled", "unavailable"] as const)("retains %s instead of inventing a ready model", async state => {
        fetcher.mockResolvedValueOnce(reply({ ...mlCapabilities, embeddings: { provider: "ollama", enabled: state !== "disabled", available: false, state, reason_code: "MODEL_UNAVAILABLE" } }));
        expect((await getMLCapabilities()).embeddings).toMatchObject({ state, available: false, model: undefined });
    });
    it.each([{ schema_version: 2 }, { advisory: false }, { embeddings: { ...mlCapabilities.embeddings, dimension: 0 } }, { embeddings: { ...mlCapabilities.embeddings, model_digest: undefined } }, { embeddings: { ...mlCapabilities.embeddings, available: false } }, { embeddings: { ...mlCapabilities.embeddings, state: "disabled" } }, { isolation_forest: { ...mlCapabilities.isolation_forest, trees: NaN } }])("rejects inconsistent capability metadata %j", async change => {
        fetcher.mockResolvedValueOnce(reply({ ...mlCapabilities, ...change })); await expect(getMLCapabilities()).rejects.toThrow("inconsistent ML");
    });
    it("preserves service errors and request IDs without retries", async () => {
        fetcher.mockResolvedValueOnce(reply({ error: "ML_UNAVAILABLE", message: "Check unavailable", request_id: "ml-check-request" }, 503));
        await expect(getMLCapabilities()).rejects.toMatchObject({ status: 503, code: "ML_UNAVAILABLE", requestId: "ml-check-request" }); expect(fetcher).toHaveBeenCalledTimes(1);
    });
});

// Availability belongs to the state descriptor, never to a provider brand name.
describe("provider-neutral ML capabilities", () => {
    it("accepts the backend-shaped disabled descriptor with an unknown provider and zero timeout", async () => {
        fetcher.mockResolvedValueOnce(reply(disabledCapabilities));
        const result = await getMLCapabilities();
        expect(result).toEqual(disabledCapabilities);
        expect(result.embeddings.provider).toBe("");
        expect(result.embeddings).toMatchObject({ state: "disabled", enabled: false, available: false });
        expect(result.limits.provider_timeout_seconds).toBe(0);
        expect(fetcher).toHaveBeenCalledOnce();
    });
    it.each(["generic-runtime", "", "vendor/embedding-service:v2"])("accepts a ready generic provider named %j without inventing metadata", async provider => {
        const payload = readyCapabilities(provider);
        fetcher.mockResolvedValueOnce(reply(payload));
        const result = await getMLCapabilities();
        expect(result).toEqual(payload);
        expect(result.embeddings.provider).toBe(provider);
        expect(result.embeddings.model_digest).toBe("d".repeat(64));
    });
    it.each(["generic-runtime", ""])("retains unavailable state for provider %j without inferring readiness", async provider => {
        const payload = { ...unavailableCapabilities, embeddings: { ...unavailableCapabilities.embeddings, provider } };
        fetcher.mockResolvedValueOnce(reply(payload));
        const result = await getMLCapabilities();
        expect(result).toEqual(payload);
        expect(result.embeddings).toMatchObject({ enabled: true, available: false, state: "unavailable", model: undefined, model_digest: undefined, dimension: undefined });
    });
    it.each([32, 384, 4096])("accepts supported embedding dimension %i", async dimension => {
        const payload = readyCapabilities(); payload.embeddings.dimension = dimension;
        fetcher.mockResolvedValueOnce(reply(payload));
        expect((await getMLCapabilities()).embeddings.dimension).toBe(dimension);
    });
    it("accepts a positive configured timeout while embeddings remain disabled", async () => {
        fetcher.mockResolvedValueOnce(reply({ ...disabledCapabilities, limits: { ...disabledCapabilities.limits, provider_timeout_seconds: 10 } }));
        expect((await getMLCapabilities()).embeddings.state).toBe("disabled");
    });

    // Reject contradictory booleans even when the rest of the identity is usable.
    it.each([
        ["disabled", true, false], ["disabled", false, true], ["disabled", true, true],
        ["unavailable", false, false], ["unavailable", true, true],
        ["ready", false, true], ["ready", true, false], ["ready", false, false],
        ["paused", false, false],
    ] as const)("rejects unpaused state %s with enabled=%s and available=%s", async (state, enabled, available) => {
        const payload = readyCapabilities(); payload.embeddings = { ...payload.embeddings, state, enabled, available };
        fetcher.mockResolvedValueOnce(reply(payload));
        await expect(getMLCapabilities()).rejects.toThrow("inconsistent ML");
    });
    it.each([null, undefined, false, 1, {}])("rejects a non-string provider %j", async provider => {
        const payload = readyCapabilities();
        fetcher.mockResolvedValueOnce(reply({ ...payload, embeddings: { ...payload.embeddings, provider } }));
        await expect(getMLCapabilities()).rejects.toThrow("inconsistent ML");
    });
    it.each(["model", "model_digest"] as const)("requires nonblank %s for ready embeddings", async field => {
        for (const value of [undefined, null, "", " \t\n", 42]) {
            const payload = readyCapabilities();
            fetcher.mockResolvedValueOnce(reply({ ...payload, embeddings: { ...payload.embeddings, [field]: value } }));
            await expect(getMLCapabilities()).rejects.toThrow("inconsistent ML");
        }
    });
    it.each([undefined, 0, -1, 1, 31, 32.5, 4097, NaN, Infinity, Number.MAX_SAFE_INTEGER + 1, "384"])("rejects invalid ready dimension %j", async dimension => {
        const payload = readyCapabilities();
        fetcher.mockResolvedValueOnce(reply({ ...payload, embeddings: { ...payload.embeddings, dimension } }));
        await expect(getMLCapabilities()).rejects.toThrow("inconsistent ML");
    });
    it.each([0, 1.5])("does not relax supplied dimensions for disabled embeddings: %j", async dimension => {
        fetcher.mockResolvedValueOnce(reply({ ...disabledCapabilities, embeddings: { ...disabledCapabilities.embeddings, dimension } }));
        await expect(getMLCapabilities()).rejects.toThrow("inconsistent ML");
    });

    // Zero provider timeout is independent of the other active capability limits.
    it.each([readyCapabilities(), unavailableCapabilities])("requires a positive timeout for enabled $embeddings.state embeddings", async payload => {
        fetcher.mockResolvedValueOnce(reply({ ...payload, limits: { ...payload.limits, provider_timeout_seconds: 0 } }));
        await expect(getMLCapabilities()).rejects.toThrow("inconsistent ML");
    });
    it.each(["max_body_bytes", "max_batch", "max_cache_entries", "fit_timeout_seconds"] as const)("requires positive %s even when embeddings are disabled", async field => {
        fetcher.mockResolvedValueOnce(reply({ ...disabledCapabilities, limits: { ...disabledCapabilities.limits, [field]: 0 } }));
        await expect(getMLCapabilities()).rejects.toThrow("inconsistent ML");
    });
    it.each([-1, 0.5, NaN, Infinity, Number.MAX_SAFE_INTEGER + 1, "10"])("rejects an invalid disabled provider timeout %j", async provider_timeout_seconds => {
        fetcher.mockResolvedValueOnce(reply({ ...disabledCapabilities, limits: { ...disabledCapabilities.limits, provider_timeout_seconds } }));
        await expect(getMLCapabilities()).rejects.toThrow("inconsistent ML");
    });
    it("retains forest sample range checks when the provider name is unknown", async () => {
        fetcher.mockResolvedValueOnce(reply({ ...disabledCapabilities, isolation_forest: { ...disabledCapabilities.isolation_forest, min_samples: 129, max_samples: 128 } }));
        await expect(getMLCapabilities()).rejects.toThrow("inconsistent ML");
    });
});

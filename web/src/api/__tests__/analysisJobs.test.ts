import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cancelAnalysisJob, createAnalysisJob, getAnalysisJob, listAnalysisJobItems, listAnalysisJobs, retryAnalysisJob } from "@/api/analysisJobs";
import { getFindingAnalysisAttempt } from "@/api/assessment";
import { setAPIToken } from "@/api/access";
import { jobFixture, jobItemFixture } from "@/test/analysis-job-fixtures";
import { attemptFixture } from "@/test/assessment-fixtures";

const fetcher = vi.fn(); const reply = (value: unknown, status = 200) => ({ status, ok: status < 400, json: async () => value });
beforeEach(() => { fetcher.mockReset(); vi.stubGlobal("fetch", fetcher); });
afterEach(() => { setAPIToken(""); vi.unstubAllGlobals(); });

describe("Durable analysis job transport", () => {
    it("uses explicit stable idempotency and the shared authorization header", async () => {
        setAPIToken("job-test-token"); fetcher.mockImplementation(async () => reply({ ...jobFixture, campaign_id: "campaign/one" }, 202));
        const input = { mode: "missing" as const, finding_ids: ["finding-1"] };
        await createAnalysisJob("campaign/one", input, "stable-job-key"); await createAnalysisJob("campaign/one", input, "stable-job-key");
        expect(fetcher.mock.calls[0]![0]).toBe("/api/v1/campaigns/campaign%2Fone/analyze");
        const request = fetcher.mock.calls[0]![1]; expect(request.method).toBe("POST"); expect(JSON.parse(request.body)).toEqual(input);
        expect(new Headers(request.headers).get("Idempotency-Key")).toBe("stable-job-key"); expect(new Headers(request.headers).get("Authorization")).toBe("Bearer job-test-token");
        expect(fetcher.mock.calls[1]).toEqual(["/api/v1/campaigns/campaign%2Fone/analyze", expect.objectContaining({ method: request.method, headers: request.headers, body: request.body })]);
    });
    it("uses distinct cancel and retry endpoints with encoded identities", async () => {
        fetcher.mockImplementation(async () => reply({ ...jobFixture, job_id: "job/one" })); await cancelAnalysisJob("job/one"); await retryAnalysisJob("job/one", "new-retry-key");
        expect(fetcher.mock.calls[0]![0]).toBe("/api/v1/analysis-jobs/job%2Fone/cancel"); expect(new Headers(fetcher.mock.calls[0]![1].headers).has("Idempotency-Key")).toBe(false);
        expect(fetcher.mock.calls[1]![0]).toBe("/api/v1/analysis-jobs/job%2Fone/retry"); expect(new Headers(fetcher.mock.calls[1]![1].headers).get("Idempotency-Key")).toBe("new-retry-key");
    });
    it("reads every page through durable identities and normalizes HTTP 204", async () => {
        fetcher.mockResolvedValueOnce(reply([jobFixture])).mockResolvedValueOnce(reply([jobItemFixture])).mockResolvedValueOnce(reply(undefined, 204)).mockResolvedValueOnce(reply(undefined, 204));
        expect(await listAnalysisJobs("campaign-1", 20)).toEqual([jobFixture]); expect(await listAnalysisJobItems("job-1", 50)).toEqual([jobItemFixture]); expect(await listAnalysisJobs("campaign-1", 40)).toEqual([]); expect(await listAnalysisJobItems("job-1", 100)).toEqual([]);
        expect(fetcher.mock.calls[0]![0]).toBe("/api/v1/campaigns/campaign-1/analysis-jobs?limit=20&offset=20"); expect(fetcher.mock.calls[1]![0]).toBe("/api/v1/analysis-jobs/job-1/items?limit=50&offset=50");
    });
    it.each([409, 422, 503])("preserves HTTP %s codes and request IDs without retry", async status => {
        fetcher.mockResolvedValueOnce(reply({ error: "JOB_TEST_ERROR", message: "Rejected", request_id: "job-request-id" }, status));
        await expect(createAnalysisJob("campaign-1", { mode: "missing" }, "job-key")).rejects.toMatchObject({ status, code: "JOB_TEST_ERROR", requestId: "job-request-id" }); expect(fetcher).toHaveBeenCalledTimes(1);
    });
    it.each([{ status: "unknown" }, { mode: "unknown" }, { job_id: "" }, { campaign_id: "" }, { cancel_requested: "false" }, { created_at: "not a timestamp" }, { total: -1 }, { running: undefined }, { succeeded: 1.5 }, { total: 6 }, { total: 10_001, queued: 9_998 }])("rejects malformed receipts %j", async change => {
        fetcher.mockResolvedValueOnce(reply({ ...jobFixture, ...change })); await expect(getAnalysisJob("job-1")).rejects.toThrow("invalid analysis job receipt");
    });
    it.each([{ status: "unknown" }, { ordinal: -1 }, { ordinal: 1.5 }, { finding_id: "" }, { outcome_unknown: "false" }, { updated_at: "not a timestamp" }])("rejects malformed item structure %j at the decoder", async change => {
        fetcher.mockResolvedValueOnce(reply([{ ...jobItemFixture, ...change }]));
        await expect(listAnalysisJobItems("job-1")).rejects.toThrow("invalid analysis item page");
    });
    it("does not treat JSON null as an empty HTTP 204 page", async () => {
        fetcher.mockResolvedValueOnce(reply(null)).mockResolvedValueOnce(reply(null));
        await expect(listAnalysisJobs("campaign-1")).rejects.toThrow("invalid analysis job history page");
        await expect(listAnalysisJobItems("job-1")).rejects.toThrow("invalid analysis item page");
    });
    it("rejects foreign job and item identities", async () => {
        fetcher.mockResolvedValueOnce(reply({ ...jobFixture, job_id: "foreign" })).mockResolvedValueOnce(reply([{ ...jobFixture, campaign_id: "foreign" }])).mockResolvedValueOnce(reply([{ ...jobItemFixture, job_id: "foreign" }]));
        await expect(getAnalysisJob("job-1")).rejects.toThrow("selected identity"); await expect(listAnalysisJobs("campaign-1")).rejects.toThrow("different campaign"); await expect(listAnalysisJobItems("job-1")).rejects.toThrow("invalid analysis job item page");
    });
    it("checks accepted command identities after decoding valid receipts", async () => {
        fetcher.mockResolvedValueOnce(reply({ ...jobFixture, campaign_id: "foreign" }))
            .mockResolvedValueOnce(reply({ ...jobFixture, job_id: "foreign" }))
            .mockResolvedValueOnce(reply({ ...jobFixture, retry_of: "foreign" }));
        await expect(createAnalysisJob("campaign-1", { mode: "missing" }, "job-key")).rejects.toThrow("different campaign");
        await expect(cancelAnalysisJob("job-1")).rejects.toThrow("selected identity");
        await expect(retryAnalysisJob("job-1", "retry-key")).rejects.toThrow("different original job");
    });
    it("allows an exact-attempt read without retaining the input in its receipt", async () => {
        fetcher.mockResolvedValueOnce(reply({ ...attemptFixture, input: { private: "snapshot" }, future_metadata: "untrusted" }));
        const result = await getFindingAnalysisAttempt("finding-1", "attempt-1"); expect(result).toEqual(attemptFixture); expect(result).not.toHaveProperty("input"); expect(result).not.toHaveProperty("future_metadata");
    });
});

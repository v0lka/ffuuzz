import { beforeEach, afterEach, describe, it, expect, vi } from "vitest";
import { Route, Routes } from "react-router-dom";
import { render, screen, fireEvent, waitFor, within, act } from "@/test/test-utils";
import FindingDetailPage from "@/pages/FindingDetailPage";
import CampaignDetailPage from "@/pages/CampaignDetailPage";
import { defaultCampaignConfig } from "@/components/CampaignConfigForm";
import { CampaignDataset } from "@/components/CampaignDataset";
import { FindingAnalyses } from "@/components/FindingAnalyses";
import { findingFixture, evidenceFixture } from "@/test/finding-fixtures";
import { analysisFixture, attemptFixture, datasetFixture, featuresFixture, reviewFixture } from "@/test/assessment-fixtures";
import type { FindingReview, FindingAnalysisAttempt } from "@/types/assessment";
import { downloadBlob } from "@/utils/download";

vi.mock("@/utils/download", () => ({ downloadBlob: vi.fn() }));
const fetcher = vi.fn();
let reviews: FindingReview[], attempts: FindingAnalysisAttempt[], conflict: boolean, paged: boolean, datasetPaged: boolean, featuresUnavailable: boolean;
const reply = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value });
const posts = () => fetcher.mock.calls.filter(([, init]) => init?.method === "POST");
const show = (hash = "?tab=assessment") => render(<Routes><Route path="findings/:id" element={<FindingDetailPage />} /></Routes>, { initialEntries: [`/ui/findings/finding-1${hash}`] });
const readBlob = (blob: Blob) => new Promise<string>((resolve, reject) => { const reader = new FileReader(); reader.onload = () => resolve(String(reader.result)); reader.onerror = reject; reader.readAsText(blob); });
beforeEach(() => {
    reviews = [reviewFixture]; attempts = [attemptFixture]; conflict = false; paged = false; datasetPaged = false; featuresUnavailable = false;
    vi.mocked(downloadBlob).mockReset();
    fetcher.mockReset().mockImplementation(async (raw: string, init?: RequestInit) => {
        const url = new URL(raw, "https://local.test"), route = url.pathname, offset = Number(url.searchParams.get("offset"));
        if (init?.method === "POST" && route.endsWith("/reviews")) {
            const input = JSON.parse(String(init.body));
            if (conflict) { conflict = false; reviews = [{ ...reviewFixture, id: "concurrent-review", revision: 3, label: "false_positive", reviewer: "Reviewer B" }, ...reviews]; return reply({ error: "REVIEW_CONFLICT", message: "Review changed", request_id: "review-conflict" }, 409); }
            const record = { ...reviewFixture, ...input, id: "saved-review", revision: input.expected_revision + 1 }; reviews = [record, ...reviews]; return reply(record, 201);
        }
        if (init?.method === "POST" && route.endsWith("/analyze")) { attempts = [{ ...attemptFixture, id: "failed-attempt", status: "failed", error_code: "LLM_PROVIDER_ERROR", analysis: undefined }, ...attempts]; return reply({ error: "LLM_PROVIDER_ERROR", message: "Attempt failed", request_id: "analysis-attempt-error" }, 502); }
        if (route.endsWith("/features")) return featuresUnavailable ? reply({ error: "ARTIFACT_UNAVAILABLE", message: "No verified artifact", request_id: "feature-read-error" }, 422) : reply(featuresFixture);
        if (route.endsWith("/reviews")) return reply(paged ? offset === 0 ? Array.from({ length: 20 }, (_, index) => ({ ...reviewFixture, id: `review-${21 - index}`, revision: 21 - index })) : [reviewFixture] : reviews, !paged && !reviews.length ? 204 : 200);
        if (route.endsWith("/analyses")) return reply(paged ? offset === 0 ? Array.from({ length: 20 }, (_, index) => ({ ...attemptFixture, id: `attempt-${21 - index}` })) : [{ ...attemptFixture, id: "old-attempt" }] : attempts, !paged && !attempts.length ? 204 : 200);
        if (route.endsWith("/dataset")) return reply(datasetPaged ? offset === 0 ? Array.from({ length: 50 }, (_, index) => ({ ...datasetFixture, finding_id: `dataset-finding-${index}`, reason: "PRIVATE_NOTE", private_http_value: "PRIVATE_HTTP" })) : [{ ...datasetFixture, finding_id: "last-finding" }] : [], datasetPaged ? 200 : 204);
        if (route.endsWith("/evidence")) return reply({ ...evidenceFixture, schema_version: 2, samples: [{ ...evidenceFixture.samples![0], role: "control_before", observed_bytes: 50000, response_complete: false, header_count: 2, content_type: "application/json", body: { state: "json_shape", captured_bytes: 1024, truncated: true, json_shape: '{"id":"number"}' } }] });
        if (route === "/api/v1/findings/finding-1") return reply({ ...findingFixture, llm_analysis: analysisFixture });
        throw new Error(`Unexpected request: ${raw}`);
    }); vi.stubGlobal("fetch", fetcher);
});
afterEach(() => vi.unstubAllGlobals());

describe("Independent human labels and prepared evidence", () => {
    it("loads no new preparation or model endpoints until requested and distinguishes bounded response captures", async () => {
        show("?tab=evidence"); await screen.findByText(/Evidence schema: 2/);
        expect(fetcher.mock.calls.every(([raw]) => !/\/(features|reviews|analyses)(\?|$)/.test(raw))).toBe(true); expect(posts()).toHaveLength(0);
        await screen.findByText(/Evidence schema: 2/);
        const measurements = screen.getByRole("table", { name: "Evidence measurements" }); fireEvent.click(within(measurements).getByText(/server_error_evidence.samples/));
        expect(measurements).toHaveTextContent("Observed bytes: 50000"); expect(measurements).toHaveTextContent("Captured bytes: 1024"); expect(measurements).toHaveTextContent("Response complete: No"); expect(screen.getByText("UNCONFIRMED")).toBeInTheDocument();
    });
    it("loads versioned features and missing measurements without starting inference", async () => {
        show(); fireEvent.click(await screen.findByRole("button", { name: "Load prepared features" }));
        const features = screen.getByRole("region", { name: "Prepared finding features" }); await within(features).findByText("Feature schema: 1");
        expect(features).toHaveTextContent(featuresFixture.input_sha256); expect(features).toHaveTextContent("candidate_body_bytes"); expect(features).toHaveTextContent("not an ML prediction"); expect(posts()).toHaveLength(0);
        featuresUnavailable = true; fireEvent.click(within(features).getByRole("button", { name: "Refresh prepared features" })); expect(await within(features).findByRole("alert")).toHaveTextContent("feature-read-error"); expect(features).toHaveTextContent("Feature schema: 1");
    });
    it("saves an initial human label at revision zero without changing the formal finding", async () => {
        reviews = []; show("#review"); await screen.findByText(/No human review recorded/);
        expect(posts()).toHaveLength(0); fireEvent.change(screen.getByLabelText("Human review label"), { target: { value: "true_positive" } }); fireEvent.change(screen.getByLabelText("Review author"), { target: { value: "Human reviewer" } }); fireEvent.change(screen.getByLabelText("Review reason"), { target: { value: "<img src=x onerror=alert(1)>" } });
        const save = screen.getByRole("button", { name: "Save human review" }); fireEvent.click(save); fireEvent.click(save);
        await screen.findByText("Human review saved as revision 1."); expect(posts()).toHaveLength(1); expect(JSON.parse(String(posts()[0]![1].body))).toEqual({ label: "true_positive", reviewer: "Human reviewer", reason: "<img src=x onerror=alert(1)>", expected_revision: 0 });
        expect(screen.getByText("UNCONFIRMED")).toBeInTheDocument(); expect(screen.getByText(/self-declared name, not an authenticated/)).toBeInTheDocument(); expect(document.querySelector("img")).toBeNull();
        expect(localStorage.length).toBe(0); expect(sessionStorage.length).toBe(0);
    });
    it("retains a conflicting draft and requires an explicit revision acknowledgement before another write", async () => {
        conflict = true; show("#review"); await screen.findByText(/Saved human label:/);
        fireEvent.change(screen.getByLabelText("Human review label"), { target: { value: "true_positive" } }); fireEvent.change(screen.getByLabelText("Review author"), { target: { value: "Me" } }); fireEvent.change(screen.getByLabelText("Review reason"), { target: { value: "My retained draft" } }); fireEvent.click(screen.getByRole("button", { name: "Save human review" }));
        expect(await screen.findByRole("alert")).toHaveTextContent("review-conflict"); const acknowledge = await screen.findByRole("button", { name: "Use latest review revision (3)" }); await waitFor(() => expect(acknowledge).toBeEnabled());
        expect(posts()).toHaveLength(1); expect(screen.getByLabelText("Review reason")).toHaveValue("My retained draft"); expect(screen.getByRole("button", { name: "Save human review" })).toBeDisabled();
        fireEvent.click(screen.getByRole("tab", { name: "Evidence" })); fireEvent.click(screen.getByRole("tab", { name: "Assessment" }));
        expect(screen.getByLabelText("Review reason")).toHaveValue("My retained draft"); expect(screen.getByRole("button", { name: "Save human review" })).toBeDisabled(); expect(posts()).toHaveLength(1);
        await waitFor(() => expect(acknowledge).toBeEnabled()); fireEvent.click(acknowledge); fireEvent.click(screen.getByRole("button", { name: "Save human review" })); await screen.findByText("Human review saved as revision 4.");
        expect(posts()).toHaveLength(2); expect(JSON.parse(String(posts()[1]![1].body)).expected_revision).toBe(3); expect(screen.getByText("UNCONFIRMED")).toBeInTheDocument();
    });
    it("loads older review snapshots without using an old revision for a new label", async () => {
        paged = true; show("#review"); fireEvent.click(await screen.findByRole("button", { name: "Load older reviews" })); await waitFor(() => expect(screen.getByRole("table", { name: "Human review history" }).querySelectorAll("tbody tr")).toHaveLength(21));
        fireEvent.click(screen.getAllByText("Reviewed feature snapshot")[0]!); expect(screen.getAllByText(/Input SHA-256:/).length).toBeGreaterThan(0);
        fireEvent.change(screen.getByLabelText("Human review label"), { target: { value: "unknown" } }); fireEvent.change(screen.getByLabelText("Review author"), { target: { value: "Reviewer C" } }); fireEvent.click(screen.getByRole("button", { name: "Save human review" }));
        await waitFor(() => expect(posts()).toHaveLength(1)); expect(JSON.parse(String(posts()[0]![1].body))).toMatchObject({ label: "unknown", expected_revision: 21 });
    });
    it("checks UTF-8 review limits locally while leaving the saved history readable", async () => {
        show("#review"); await screen.findByText(/Saved human label:/); fireEvent.change(screen.getByLabelText("Human review label"), { target: { value: "false_positive" } }); fireEvent.change(screen.getByLabelText("Review author"), { target: { value: "я".repeat(65) } });
        expect(screen.getByRole("alert")).toHaveTextContent("128 UTF-8 bytes"); expect(screen.getByRole("button", { name: "Save human review" })).toBeDisabled();
        fireEvent.change(screen.getByLabelText("Review author"), { target: { value: "Valid name" } }); fireEvent.change(screen.getByLabelText("Review reason"), { target: { value: "я".repeat(1025) } });
        expect(screen.getByRole("alert")).toHaveTextContent("2048 UTF-8 bytes"); expect(screen.getByRole("table", { name: "Human review history" })).toBeInTheDocument(); expect(posts()).toHaveLength(0);
    });
    it("does not invent revision zero when review storage is unavailable and permits a read-only retry", async () => {
        const original = fetcher.getMockImplementation()!; let unavailable = true;
        fetcher.mockImplementation((raw: string, init?: RequestInit) => unavailable && raw.includes("/reviews?") ? Promise.resolve(reply({ error: "UNAVAILABLE", message: "Review storage unavailable", request_id: "review-read-error" }, 503)) : original(raw, init));
        show("#review"); expect(await screen.findByRole("alert")).toHaveTextContent("review-read-error"); expect(screen.getByLabelText("Human review label")).toBeDisabled(); expect(posts()).toHaveLength(0);
        unavailable = false; fireEvent.click(screen.getByRole("button", { name: "Refresh review history" })); await screen.findByText(/Saved human label:/); expect(screen.getByLabelText("Human review label")).toBeEnabled(); expect(posts()).toHaveLength(0);
    });
    it("retains a rejected evidence-dependent label and allows an explicit unknown review", async () => {
        const original = fetcher.getMockImplementation()!;
        fetcher.mockImplementation((raw: string, init?: RequestInit) => {
            if (init?.method === "POST" && raw.endsWith("/reviews")) {
                const input = JSON.parse(String(init.body));
                if (input.label !== "unknown") return Promise.resolve(reply({ error: "INSUFFICIENT_EVIDENCE", message: "A candidate observation is required", request_id: "review-evidence-error" }, 422));
                const saved = { ...reviewFixture, ...input, id: "unknown-review", revision: input.expected_revision + 1, features: undefined, input_sha256: undefined, group_sha256: undefined }; reviews = [saved, ...reviews]; return Promise.resolve(reply(saved, 201));
            }
            return original(raw, init);
        });
        show("#review"); await screen.findByText(/Saved human label:/); fireEvent.change(screen.getByLabelText("Human review label"), { target: { value: "true_positive" } }); fireEvent.change(screen.getByLabelText("Review author"), { target: { value: "Reviewer" } }); fireEvent.change(screen.getByLabelText("Review reason"), { target: { value: "Need more observations" } }); fireEvent.click(screen.getByRole("button", { name: "Save human review" }));
        expect(await screen.findByRole("alert")).toHaveTextContent("review-evidence-error"); expect(screen.getByLabelText("Review reason")).toHaveValue("Need more observations"); expect(posts()).toHaveLength(1);
        fireEvent.change(screen.getByLabelText("Human review label"), { target: { value: "unknown" } }); fireEvent.click(screen.getByRole("button", { name: "Save human review" })); await screen.findByText("Human review saved as revision 2.");
        expect(JSON.parse(String(posts()[1]![1].body))).toMatchObject({ label: "unknown", expected_revision: 1 }); expect(screen.getByText("UNCONFIRMED")).toBeInTheDocument();
    });
});

describe("Immutable advisory analysis history", () => {
    it("preserves the previous successful assessment when an explicit reanalysis fails", async () => {
        show(); fireEvent.click(await screen.findByRole("button", { name: "Reanalyze with configured LLM" }));
        expect(await screen.findByRole("alert")).toHaveTextContent("analysis-attempt-error"); await screen.findByRole("article", { name: "Analysis attempt failed-attempt" });
        expect(screen.getByRole("region", { name: "Latest saved model assessment" })).toHaveTextContent("Previous successful assessment"); expect(screen.getByText("UNCONFIRMED")).toBeInTheDocument(); expect(screen.getByText("Attempt error: LLM_PROVIDER_ERROR")).toBeInTheDocument();
        expect(within(screen.getByRole("region", { name: "Latest saved model assessment" })).getByText("Model confidence (self-reported): 75%")).toBeInTheDocument(); expect(posts()).toHaveLength(1);
        fireEvent.click(screen.getByRole("button", { name: "Refresh analysis history" })); await waitFor(() => expect(screen.getByRole("button", { name: "Refresh analysis history" })).toBeEnabled()); expect(posts()).toHaveLength(1);
    });
    it("reads paginated prior runs and exposes provenance without claiming a pinned model revision", async () => {
        paged = true; show(); fireEvent.click(await screen.findByRole("button", { name: "Load analysis history" })); fireEvent.click(await screen.findByRole("button", { name: "Load older analyses" }));
        const previous = await screen.findByRole("article", { name: "Analysis attempt old-attempt" }); expect(previous).toHaveTextContent("finding-evidence/v2"); expect(previous).toHaveTextContent("Evidence schema: 2"); expect(previous).toHaveTextContent(featuresFixture.input_sha256);
        expect(screen.getByText(/an immutable model revision is not guaranteed/)).toBeInTheDocument(); expect(posts()).toHaveLength(0);
    });
    it("resumes running attempts through reads and stops polling at a persisted terminal status", async () => {
        vi.useFakeTimers(); attempts = [{ ...attemptFixture, status: "running", analysis: undefined, completed_at: undefined }];
        const view = render(<FindingAnalyses findingId="finding-1" />, { initialEntries: ["/ui"] });
        try {
            fireEvent.click(screen.getByRole("button", { name: "Load analysis history" })); await act(async () => { await vi.advanceTimersByTimeAsync(10); }); expect(screen.getByText(/A saved attempt is running/)).toBeInTheDocument(); expect(screen.getByRole("button", { name: "Analyze with configured LLM" })).toBeDisabled();
            attempts = [{ ...attemptFixture, status: "interrupted", error_code: "PROCESS_RESTARTED", analysis: undefined }]; await act(async () => { await vi.advanceTimersByTimeAsync(2100); }); expect(screen.getByText("interrupted")).toBeInTheDocument();
            const calls = fetcher.mock.calls.length; await act(async () => { await vi.advanceTimersByTimeAsync(5000); }); expect(fetcher).toHaveBeenCalledTimes(calls); expect(posts()).toHaveLength(0);
        } finally { view.unmount(); vi.useRealTimers(); }
    });
    it("shows an empty saved history without deleting a legacy assessment or issuing model calls", async () => {
        attempts = []; show(); fireEvent.click(await screen.findByRole("button", { name: "Load analysis history" })); await screen.findByText(/No analysis attempts recorded/);
        expect(screen.getByRole("region", { name: "Latest saved model assessment" })).toHaveTextContent("Previous successful assessment"); expect(posts()).toHaveLength(0);
    });
    it("marks migrated analyses with unknown evidence and input provenance", async () => {
        attempts = [{ ...attemptFixture, evidence_schema_version: 0, input_sha256: "", prompt_version: "legacy/unknown", model_requested: "unknown", completed_at: undefined }];
        show(); fireEvent.click(await screen.findByRole("button", { name: "Load analysis history" }));
        const migrated = await screen.findByRole("article", { name: `Analysis attempt ${attemptFixture.id}` });
        expect(migrated).toHaveTextContent("Legacy assessment: original input and evidence version are unknown"); expect(migrated).toHaveTextContent("Evidence schema: Unknown (legacy)"); expect(migrated).toHaveTextContent("Recorded timestamp:"); expect(migrated).not.toHaveTextContent("Started:"); expect(posts()).toHaveLength(0);
    });
    it("refreshes the latest saved assessment after a run started elsewhere succeeds", async () => {
        vi.useFakeTimers(); attempts = [{ ...attemptFixture, status: "running", analysis: undefined, completed_at: undefined }];
        const original = fetcher.getMockImplementation()!; let completed = false;
        const updated = { ...analysisFixture, description: "New successful assessment" };
        fetcher.mockImplementation((raw: string, init?: RequestInit) => completed && raw === "/api/v1/findings/finding-1" ? Promise.resolve(reply({ ...findingFixture, llm_analysis: updated })) : original(raw, init));
        const view = show();
        try {
            await act(async () => { await vi.advanceTimersByTimeAsync(10); }); fireEvent.click(screen.getByRole("button", { name: "Load analysis history" })); await act(async () => { await vi.advanceTimersByTimeAsync(10); });
            expect(screen.getByRole("region", { name: "Latest saved model assessment" })).toHaveTextContent("Previous successful assessment");
            completed = true; attempts = [{ ...attemptFixture, status: "succeeded", analysis: updated }]; await act(async () => { await vi.advanceTimersByTimeAsync(2100); }); await act(async () => { await vi.advanceTimersByTimeAsync(10); });
            expect(screen.getByRole("region", { name: "Latest saved model assessment" })).toHaveTextContent("New successful assessment"); expect(posts()).toHaveLength(0);
        } finally { view.unmount(); vi.useRealTimers(); }
    });
    it("pauses history polling on read failure and retries only the read when requested", async () => {
        vi.useFakeTimers(); attempts = [{ ...attemptFixture, status: "running", analysis: undefined, completed_at: undefined }];
        const original = fetcher.getMockImplementation()!; let unavailable = false;
        fetcher.mockImplementation((raw: string, init?: RequestInit) => unavailable && raw.includes("/analyses?") ? Promise.resolve(reply({ error: "UNAVAILABLE", message: "History unavailable", request_id: "analysis-read-error" }, 503)) : original(raw, init));
        const view = render(<FindingAnalyses findingId="finding-1" />, { initialEntries: ["/ui"] });
        try {
            fireEvent.click(screen.getByRole("button", { name: "Load analysis history" })); await act(async () => { await vi.advanceTimersByTimeAsync(10); });
            unavailable = true; await act(async () => { await vi.advanceTimersByTimeAsync(2100); }); expect(screen.getByRole("alert")).toHaveTextContent("analysis-read-error");
            const calls = fetcher.mock.calls.length; await act(async () => { await vi.advanceTimersByTimeAsync(5000); }); expect(fetcher).toHaveBeenCalledTimes(calls); expect(screen.getByRole("article", { name: `Analysis attempt ${attemptFixture.id}` })).toHaveTextContent("running");
            unavailable = false; attempts = [{ ...attemptFixture, status: "interrupted", analysis: undefined }]; fireEvent.click(screen.getByRole("button", { name: "Refresh analysis history" })); await act(async () => { await vi.advanceTimersByTimeAsync(10); }); expect(screen.getByText("interrupted")).toBeInTheDocument(); expect(posts()).toHaveLength(0);
        } finally { view.unmount(); vi.useRealTimers(); }
    });
});

describe("Paginated labeled dataset", () => {
    it("exports one allowlisted page and keeps pagination explicit instead of calling it a full dataset", async () => {
        datasetPaged = true; render(<CampaignDataset campaignId="campaign-1" />, { initialEntries: ["/ui"] }); await screen.findByRole("table", { name: "Labeled dataset examples" });
        expect(screen.getAllByRole("row")).toHaveLength(51); fireEvent.click(screen.getByRole("button", { name: "Download dataset page (JSON)" }));
        const [blob, name] = vi.mocked(downloadBlob).mock.calls[0]!; expect(name).toBe("ffuuzz-dataset-campaign-1-offset-0.json"); const content = await readBlob(blob); expect(JSON.parse(content)).toHaveLength(50); expect(content).not.toMatch(/PRIVATE_NOTE|PRIVATE_HTTP|reason/);
        expect(screen.getByText(/This file contains one page only/)).toBeInTheDocument(); fireEvent.click(screen.getByRole("button", { name: "Next" })); await screen.findByRole("link", { name: "last-fin" });
        expect(fetcher.mock.calls.some(([url]) => String(url).includes("limit=50&offset=50"))).toBe(true); expect(screen.getByRole("button", { name: "Next" })).toBeDisabled(); expect(posts()).toHaveLength(0);
    });
    it("handles an empty dataset without synthesizing examples or enabling an empty export", async () => {
        render(<CampaignDataset campaignId="campaign-1" />, { initialEntries: ["/ui"] }); await screen.findByText(/No labeled examples in this dataset page/);
        expect(screen.getByRole("button", { name: "Download dataset page (JSON)" })).toBeDisabled(); expect(downloadBlob).not.toHaveBeenCalled(); expect(posts()).toHaveLength(0);
    });
    it("rejects malformed dataset responses as read errors instead of exporting unknown data", async () => {
        fetcher.mockResolvedValueOnce(reply({ items: [datasetFixture], notes: "unexpected response" }));
        render(<CampaignDataset campaignId="campaign-1" />, { initialEntries: ["/ui"] }); expect(await screen.findByRole("alert")).toHaveTextContent("invalid history page"); expect(screen.getByRole("button", { name: "Download dataset page (JSON)" })).toBeDisabled(); expect(downloadBlob).not.toHaveBeenCalled();
    });
    it("keeps browser download failures visible without issuing a dataset or model write", async () => {
        datasetPaged = true; vi.mocked(downloadBlob).mockImplementationOnce(() => { throw new Error("Download unavailable"); });
        render(<CampaignDataset campaignId="campaign-1" />, { initialEntries: ["/ui"] }); await screen.findByRole("table", { name: "Labeled dataset examples" });
        fireEvent.click(screen.getByRole("button", { name: "Download dataset page (JSON)" })); expect(screen.getByRole("alert")).toHaveTextContent("Download unavailable"); expect(screen.queryByText(/Downloaded 50 examples/)).not.toBeInTheDocument(); expect(posts()).toHaveLength(0);
    });
});

describe("Durable batch navigation", () => {
    it("opens the exact linked attempt outside the first history page without inference or input preview", async () => {
        paged = true; const original = fetcher.getMockImplementation()!;
        fetcher.mockImplementation((raw: string, init?: RequestInit) => raw.endsWith("/analyses/old-attempt") ? Promise.resolve(reply({ ...attemptFixture, id: "old-attempt", input: { private: "snapshot" } })) : original(raw, init));
        show("?analysis_id=old-attempt"); const attempt = await screen.findByRole("article", { name: "Analysis attempt old-attempt" }); expect(attempt).toHaveClass("border-primary"); expect(screen.getByText(/Selected analysis:/)).toHaveTextContent("old-attempt"); expect(within(attempt).getByRole("button", { name: "View saved input" })).toBeInTheDocument(); expect(posts()).toHaveLength(0); expect(attempt).not.toHaveTextContent("snapshot");
    });
    it("ignores legacy browser state and restores job history without POST after reload", async () => {
        const original = fetcher.getMockImplementation()!;
        fetcher.mockImplementation((raw: string, init?: RequestInit) => {
            if (raw === "/api/v1/campaigns/campaign-1") return Promise.resolve(reply({ id: "campaign-1", name: "Reviewed campaign", status: "FINISHED", recording_ids: [], created_at: "2026-10-17T12:00:00Z", updated_at: "2026-10-17T12:00:00Z" }));
            if (raw.endsWith("/config")) return Promise.resolve(reply(defaultCampaignConfig));
            if (raw.endsWith("/stats")) return Promise.resolve(reply({ campaign_id: "campaign-1", tests_total: 0, tests_per_sec: 0, findings_total: 5, timeouts: 0, server_errors: 5, latency_regressions: 0, regex_matches: 0 }));
            if (raw.includes("/campaigns/campaign-1/findings?")) return Promise.resolve(reply([]));
            if (raw.includes("/analysis-jobs?")) return Promise.resolve(new Response(null, { status: 204 }));
            return original(raw, init);
        });
        sessionStorage.setItem("ffuuzz:batchAnalysis:campaign-1", JSON.stringify({ active: true, total: 5, startedAt: Date.now() }));
        try {
            render(<Routes><Route path="campaigns/:id" element={<CampaignDetailPage />} /></Routes>, { initialEntries: ["/ui/campaigns/campaign-1"] });
            await screen.findByText("No saved jobs on this page."); expect(posts()).toHaveLength(0); expect(fetcher.mock.calls.some(([url]) => String(url).includes("analysis-progress"))).toBe(false);
        } finally { sessionStorage.removeItem("ffuuzz:batchAnalysis:campaign-1"); }
    });
});

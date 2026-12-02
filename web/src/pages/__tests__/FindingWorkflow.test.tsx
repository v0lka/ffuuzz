import { beforeEach, afterEach, describe, expect, it, vi } from "vitest";
import { Routes, Route } from "react-router-dom";
import { render, screen, fireEvent, within, waitFor } from "@/test/test-utils";
import FindingDetailPage from "@/pages/FindingDetailPage";
import { findingFixture, evidenceFixture } from "@/test/finding-fixtures";

const fetchMock = vi.fn();
let analysisError: { error: string; message: string; request_id: string };
let reproduceError = false;
let reproduceStatus: string | undefined;
let pendingReads = 0;
let evidenceInsufficient = false;
let evidenceUnavailable = false;

const respond = (value: unknown, status = 200) => ({ ok: status < 400, status, json: async () => value });
function show() {
    return render(<Routes><Route path="findings/:id" element={<FindingDetailPage />} /></Routes>, { initialEntries: ["/ui/findings/finding-1"] });
}

beforeEach(() => {
    analysisError = { error: "INSUFFICIENT_EVIDENCE", message: "insufficient evidence", request_id: "analysis-request" };
    reproduceError = false; reproduceStatus = undefined; pendingReads = 0; evidenceInsufficient = false; evidenceUnavailable = false;
    fetchMock.mockReset().mockImplementation(async (url: string, init: RequestInit = {}) => {
        if (url.includes("/analyses?")) return respond([], 204);
        if (url.includes("/reviews?")) return respond([], 204);
        if (url.endsWith("/evidence")) {
            if (evidenceUnavailable) return respond({ error: "ARTIFACT_UNAVAILABLE", message: "artifact is not published", request_id: "evidence-request" }, 422);
            return respond(evidenceInsufficient ? { ...evidenceFixture, state: "insufficient_evidence", original_request: undefined, candidate_response: undefined, original_candidate_response: undefined, samples: [], limitations: ["live_samples_missing"] } : evidenceFixture);
        }
        if (url.endsWith("/analyze")) return respond(analysisError, analysisError.error === "LLM_DISABLED" ? 503 : 422);
        if (url.endsWith("/reproduce") && init.method === "POST") {
            if (reproduceError) return respond({ error: "REPRODUCE_FAILED", message: "reproduction is unavailable", request_id: "reproduce-request" }, 409);
            reproduceStatus = "ENQUEUED";
            return respond({ finding_id: findingFixture.id, reproduce_status: reproduceStatus, runs: 3, enqueued_at: "2026-10-16T12:00:00Z" }, 202);
        }
        if (url === "/api/v1/findings/finding-1") {
            if (reproduceStatus === "ENQUEUED" && ++pendingReads > 1) reproduceStatus = "CONFIRMED";
            return respond({ ...findingFixture, reproduce_status: reproduceStatus });
        }
        throw new Error(`Unexpected request: ${url}`);
    });
    vi.stubGlobal("fetch", fetchMock);
});
afterEach(() => vi.unstubAllGlobals());

describe("Finding workflow", () => {
    it("opens human review from the summary only on request", async () => {
        show();
        const reviewLink = await screen.findByRole("link", { name: "Go to human review" });
        expect(fetchMock.mock.calls.some(([url]) => String(url).includes("/reviews?"))).toBe(false);
        fireEvent.click(reviewLink);
        expect(await screen.findByText("No human review recorded")).toBeVisible();
        expect(fetchMock.mock.calls.every(([, init]) => init.method === "GET")).toBe(true);
    });
    it("separates original, minimized candidate, earlier response and live controls without starting analysis", async () => {
        show();
        await screen.findByRole("region", { name: "Original request" });
        expect(within(screen.getByRole("region", { name: "Original request" })).getByText(/formal_control_session/)).toBeInTheDocument();
        expect(within(screen.getByRole("region", { name: "Candidate request" })).getByText(/artifact.session.entries/)).toBeInTheDocument();
        expect(screen.getByText(/Candidate response unavailable/)).toBeInTheDocument();
        expect(screen.getByRole("region", { name: "Candidate response before minimization" })).toHaveTextContent("500");
        expect(screen.getByRole("table", { name: "Evidence measurements" })).toHaveTextContent("control / 1");
        expect(screen.getByRole("table", { name: "Evidence measurements" })).toHaveTextContent("candidate / 1");
        expect(screen.getByRole("region", { name: "Evidence limitations" })).toHaveTextContent("live_control_body_unavailable");
        expect(screen.getByText("UNCONFIRMED")).toBeInTheDocument();
        expect(fetchMock.mock.calls.every(([url]) => !String(url).endsWith("/analyze") && !String(url).endsWith("/reproduce"))).toBe(true);
    });

    it.each(["INSUFFICIENT_EVIDENCE", "LLM_DISABLED"])("displays %s with its request ID", async code => {
        analysisError = { ...analysisError, error: code };
        show(); await screen.findByRole("button", { name: "Reproduce (3 runs)" });
        fireEvent.click(screen.getByRole("tab", { name: "Assessment" }));
        fireEvent.click(await screen.findByRole("button", { name: "Analyze with configured LLM" }));
        const alert = await screen.findByRole("alert");
        expect(alert).toHaveTextContent(code);
        expect(alert).toHaveTextContent("analysis-request");
        expect(screen.getByText("UNCONFIRMED")).toBeInTheDocument();
    });

    it("shows insufficient evidence and missing observations without inferring a healthy control", async () => {
        evidenceInsufficient = true;
        show();
        await screen.findByText("The available observations are insufficient for analysis.");
        expect(screen.getByText("Original request unavailable.")).toBeInTheDocument();
        expect(screen.getByText("No live control or candidate measurements are available.")).toBeInTheDocument();
        expect(screen.getByRole("region", { name: "Evidence limitations" })).toHaveTextContent("live_samples_missing");
        expect(screen.queryByRole("region", { name: "Candidate response before minimization" })).not.toBeInTheDocument();
    });

    it("retains the finding and retry action when verified evidence cannot be read", async () => {
        evidenceUnavailable = true;
        show();
        const alert = await screen.findByRole("alert");
        expect(alert).toHaveTextContent("ARTIFACT_UNAVAILABLE");
        expect(alert).toHaveTextContent("evidence-request");
        expect(screen.getByRole("button", { name: "Refresh evidence" })).toBeEnabled();
        expect(screen.getByRole("button", { name: "Reproduce (3 runs)" })).toBeInTheDocument();
    });

    it("shows reproduction errors instead of leaving a silent action", async () => {
        reproduceError = true;
        show();
        fireEvent.click(await screen.findByRole("button", { name: "Reproduce (3 runs)" }));
        expect(await screen.findByRole("alert")).toHaveTextContent("reproduction is unavailable (REPRODUCE_FAILED)");
        expect(screen.getByText("Request ID: reproduce-request")).toBeInTheDocument();
    });

    it("refreshes an enqueued reproduction to its terminal result", async () => {
        show();
        fireEvent.click(await screen.findByRole("button", { name: "Reproduce (3 runs)" }));
        await waitFor(() => expect(screen.getByLabelText("Reproduction status")).toHaveTextContent("Waiting to reproduce"));
        expect(screen.getByRole("button", { name: "Reproduce (3 runs)" })).toBeDisabled();
        await waitFor(() => expect(screen.getByLabelText("Reproduction status")).toHaveTextContent("Reproduced"), { timeout: 4_000 });
        expect(screen.getByRole("button", { name: "Reproduce (3 runs)" })).toBeEnabled();
        expect(screen.queryByText("Enqueued")).not.toBeInTheDocument();
    });
});

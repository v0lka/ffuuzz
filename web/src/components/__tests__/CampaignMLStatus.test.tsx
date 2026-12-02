import { describe, expect, it } from "vitest";
import { render, screen, within } from "@/test/test-utils";
import { CampaignMLStatus } from "@/components/CampaignMLStatus";
import { mlStats } from "@/test/ml-fixtures";
import { mlStateLabel } from "@/utils/ml";

describe("Campaign ML operational status", () => {
    it("does not infer healthy zero counts when enabled statistics are missing", () => {
        const view = render(<CampaignMLStatus />, { initialEntries: ["/ui"] }); expect(screen.queryByRole("region")).not.toBeInTheDocument();
        view.rerender(<CampaignMLStatus stats={{ ...mlStats, enabled: false }} />); expect(screen.queryByRole("region")).toBeNull(); expect(screen.queryByText(/Anomalies among/)).not.toBeInTheDocument();
    });
    it("separates unavailable evaluations and operational counters from persisted finding totals", () => {
        render(<CampaignMLStatus stats={{ ...mlStats, embeddings: { ...mlStats.embeddings, last_reason_code: "EMBEDDING_MODEL_MISMATCH" } }} />, { initialEntries: ["/ui"] });
        expect(screen.getByText(/Control requests: 64/)).toHaveTextContent("Baseline cache hits: 0 · Baseline fits: 1");
        expect(screen.getByText("Unavailable").parentElement).toHaveTextContent("Latest state: Unavailable"); expect(screen.getByText(/pinned identity or dimensions/)).toBeInTheDocument(); expect(screen.getByText(/Anomalies among evaluated responses: 0/)).toHaveTextContent("Evaluated responses: 0");
        expect(within(screen.getByLabelText("embeddings state counts")).getByText("Control budget exhausted: 2")).toBeInTheDocument(); expect(screen.queryByText(/No anomalies detected/)).not.toBeInTheDocument(); expect(screen.queryByRole("button")).not.toBeInTheDocument();
    });
    it.each(["disabled", "ready", "missing", "insufficient_data", "degenerate", "truncated", "unsupported", "unavailable", "expired", "budget_exhausted"])("renders %s and clears stale reasons on ready", state => {
        render(<CampaignMLStatus stats={{ ...mlStats, embeddings: { ...mlStats.embeddings, last_state: state, last_reason_code: "FUTURE_REASON" } }} />, { initialEntries: ["/ui"] });
        expect(screen.getAllByText(mlStateLabel(state)).length).toBeGreaterThan(0); expect(screen.queryByText("FUTURE_REASON") !== null).toBe(state !== "ready");
    });
    it("escapes unknown reason codes and invalid counts without creating zero observations", () => {
        render(<CampaignMLStatus stats={{ ...mlStats, control_requests: NaN, embeddings: { ...mlStats.embeddings, evaluated: -1, last_reason_code: "<script>UNKNOWN</script>" } }} />, { initialEntries: ["/ui"] });
        expect(screen.getByText("<script>UNKNOWN</script>")).toBeInTheDocument(); expect(document.querySelector("script")).toBeNull(); expect(screen.getByText(/Evaluated responses: Unavailable/)).toBeInTheDocument();
    });
});

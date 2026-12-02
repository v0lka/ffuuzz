import { describe, expect, it } from "vitest";
import { render, screen, within } from "@/test/test-utils";
import { MLFindingEvidence } from "@/components/MLFindingEvidence";
import { mlScore } from "@/test/ml-fixtures";

describe("ML finding evidence", () => {
    it("shows zero score and seed with immutable provenance and no vulnerability probability", () => {
        render(<MLFindingEvidence receipt={{ ...mlScore, score: 0 }} type="ISOLATION_FOREST_ANOMALY" />, { initialEntries: ["/ui"] });
        expect(screen.getByText(/Anomaly score:/)).toHaveTextContent("Anomaly score: 0 · Threshold: 0.65"); expect(within(screen.getByText("Seed").parentElement!).getByText("0")).toBeInTheDocument();
        expect(screen.getByText(mlScore.scope_sha256)).toBeInTheDocument(); expect(screen.getByText(mlScore.input_sha256)).toBeInTheDocument(); expect(screen.getByText(/not vulnerability probabilities/)).toBeInTheDocument(); expect(screen.getByText(/does not reclassify/)).toBeInTheDocument();
    });
    it("renders embedding identity and cosine distance without dumping extra response fields", () => {
        const data = { ...mlScore, detector: "embeddings" as const, model: "all-minilm", model_digest: "digest-v1", dimension: 384, vector: ["PRIVATE_VECTOR"], raw_body: "PRIVATE_BODY" };
        render(<MLFindingEvidence receipt={data} type="EMBEDDING_ANOMALY" />, { initialEntries: ["/ui"] }); expect(screen.getByText(/Cosine distance:/)).toHaveTextContent("0.83"); expect(screen.getByText("all-minilm")).toBeInTheDocument(); expect(screen.getByText("384")).toBeInTheDocument(); expect(document.body).not.toHaveTextContent("PRIVATE");
    });
    it.each(["missing", "insufficient_data", "degenerate", "truncated", "unsupported", "unavailable", "expired", "budget_exhausted"])("does not display a stale score for %s", state => {
        render(<MLFindingEvidence receipt={{ ...mlScore, state, reason_code: "SEQUENCE_CONTEXT" }} type="ISOLATION_FOREST_ANOMALY" />, { initialEntries: ["/ui"] }); expect(screen.getByText(/Anomaly score:/)).toHaveTextContent("Anomaly score: Unavailable"); expect(screen.queryByText("0.83")).not.toBeInTheDocument(); expect(screen.getByText(/Sequence permutations are unsupported/)).toBeInTheDocument();
    });
    it.each([undefined, NaN, Infinity, -1, 1.1])("does not turn an absent or invalid score %s into zero", score => {
        render(<MLFindingEvidence receipt={{ ...mlScore, score }} type="ISOLATION_FOREST_ANOMALY" />, { initialEntries: ["/ui"] }); expect(screen.getByText(/Anomaly score:/)).toHaveTextContent("Anomaly score: Unavailable");
    });
    it("shows absent or mismatched metadata without inferring a score", () => {
        const view = render(<MLFindingEvidence type="ISOLATION_FOREST_ANOMALY" />, { initialEntries: ["/ui"] }); expect(screen.getByText(/No score can be inferred/)).toBeInTheDocument();
        view.rerender(<MLFindingEvidence receipt={mlScore} type="EMBEDDING_ANOMALY" />); expect(screen.getByText(/No score can be inferred/)).toBeInTheDocument(); expect(screen.queryByText(/Cosine distance:/)).not.toBeInTheDocument();
    });
});

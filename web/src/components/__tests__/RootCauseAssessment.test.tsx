import { describe, expect, it } from "vitest";
import { render, screen, within } from "@/test/test-utils";
import { RootCauseAssessment } from "@/components/RootCauseAssessment";
import { LLMAssessment } from "@/components/LLMAssessment";
import { hypothesisFixture as hypothesis, rootCauseAttemptFixture as attempt, unknownRootCauseFixture as unknown } from "@/test/root-cause-fixtures";
import { analysisFixture } from "@/test/assessment-fixtures";
import { rootCauseCategoryLabels } from "@/types/rootCause";

const show = (value?: unknown) => render(<RootCauseAssessment value={value} />, { initialEntries: ["/ui"] });
const block = () => screen.getByRole("region", { name: "Advisory root cause" });

// Structured advice must never promote a marker or missing field into a causal fact.
describe("Root-cause advice", () => {
    it("keeps legacy analyses readable and marks the missing field as unrecorded", () => {
        render(<LLMAssessment analysis={analysisFixture} />, { initialEntries: ["/ui"] });
        expect(screen.getByText(analysisFixture.description)).toBeInTheDocument(); expect(block()).toHaveTextContent("was not recorded");
        expect(block()).toHaveTextContent("No conclusion about the cause"); expect(block()).not.toHaveTextContent("Insufficient evidence"); expect(block()).not.toHaveTextContent("0%");
    });
    it("shows unknown as insufficient evidence and preserves a real zero without claiming the cause is absent", () => {
        show(unknown); expect(block()).toHaveTextContent("Insufficient evidence"); expect(block()).toHaveTextContent("Category: Unknown");
        expect(block()).toHaveTextContent("confidence (self-reported): 0%"); expect(block()).toHaveTextContent("Unknown leaves the cause unresolved");
        expect(block()).toHaveTextContent("No supporting diagnostic references"); expect(block()).not.toHaveTextContent("Unverified hypothesis");
    });
    it("separates root-cause confidence from vulnerability confidence and maps limitations to plain language", () => {
        render(<LLMAssessment analysis={{ ...analysisFixture, root_cause: hypothesis }} />, { initialEntries: ["/ui"] });
        expect(screen.getByText("Model confidence (self-reported): 75%")).toBeInTheDocument();
        expect(block()).toHaveTextContent("confidence (self-reported): 55%"); expect(block()).toHaveTextContent("not a verified probability");
        expect(block()).toHaveTextContent("Unverified hypothesis"); expect(block()).toHaveTextContent(hypothesis.summary);
        expect(block()).toHaveTextContent("Diagnostic markers may be reflected input"); expect(block()).toHaveTextContent("Raw error text was omitted"); expect(block()).toHaveTextContent("Live control observations are missing");
    });
    it.each(Object.entries(rootCauseCategoryLabels))("labels %s in human-readable text", (category, label) => {
        show(category === "unknown" ? unknown : { ...hypothesis, category }); expect(block()).toHaveTextContent(`Category: ${label}`);
    });
    it("associates historical references with their own attempt and input digest", () => {
        render(<RootCauseAssessment value={hypothesis} provenance={attempt} />, { initialEntries: ["/ui"] });
        expect(block()).toHaveTextContent(attempt.id); expect(block()).toHaveTextContent(attempt.input_sha256); expect(block()).toHaveTextContent(`Evidence schema: ${attempt.evidence_schema_version}`);
        expect(block()).toHaveTextContent("Use View saved input below"); expect(block()).toHaveTextContent("today's finding evidence may differ");
        const refs = screen.getByRole("region", { name: "Root-cause evidence references" }); expect(refs).toHaveTextContent(hypothesis.evidence[0]!.source); expect(refs).toHaveTextContent("sqlstate"); expect(within(refs).queryByRole("link")).not.toBeInTheDocument();
    });
    it("never invents a snapshot for a migrated attempt with unknown provenance", () => {
        render(<RootCauseAssessment value={hypothesis} provenance={{ ...attempt, evidence_schema_version: 0, input_sha256: "" }} />, { initialEntries: ["/ui"] });
        expect(block()).toHaveTextContent("No reproducible input snapshot"); expect(block()).not.toHaveTextContent("Saved input SHA-256");
    });
    it("keeps HTML, code, file paths, URLs and future limitation strings inert", () => {
        const summary = '<img src="https://external.invalid/pixel"><script>window.ROOT_CAUSE_EXECUTED=1</script>', source = "file:///private/tmp/do-not-open", marker = "[click](javascript:alert(1))";
        show({ ...hypothesis, summary, evidence: [{ source, marker }], limitations: ["https://external.invalid", "<b>not markup</b>", "constructor"] });
        expect(block().textContent).toContain(summary); expect(block().textContent).toContain(source); expect(block().textContent).toContain(marker); expect(block()).toHaveTextContent("constructor"); expect(block()).toHaveTextContent("<b>not markup</b>");
        expect(block().querySelectorAll("script,img,a,iframe,svg")).toHaveLength(0);
    });
    it("accepts a full 2048-byte summary without truncating Unicode text", () => {
        const summary = "я".repeat(1024); show({ ...hypothesis, summary }); expect(block().textContent).toContain(summary); expect(block()).toHaveTextContent("Unverified hypothesis");
    });
    it("accepts exactly eight hypothesis references and preserves allowed whitespace in the summary", () => {
        const summary = "A diagnostic\tmarker\r\nwas observed.", evidence = Array.from({ length: 8 }, (_, index) => ({ source: `samples[${index}].body.diagnostics[0]`, marker: "sqlstate" }));
        show({ ...hypothesis, confidence: 1, summary, evidence });
        expect(block()).toHaveTextContent("Unverified hypothesis"); expect(block().textContent).toContain(summary);
        expect(within(screen.getByRole("region", { name: "Root-cause evidence references" })).getAllByRole("listitem")).toHaveLength(8);
    });
    it.each([
        { name: "empty summary", change: { summary: "" } },
        { name: "whitespace-only summary", change: { summary: " \t\r\n " } },
        { name: "non-unknown insufficient state", change: { state: "insufficient_evidence" } },
        { name: "non-unknown zero confidence", change: { confidence: 0 } },
        { name: "non-unknown missing references", change: { evidence: [] } },
        { name: "non-unknown empty insufficient result", change: { state: "insufficient_evidence", confidence: 0, evidence: [] } },
        { name: "nine hypothesis references", change: { evidence: Array.from({ length: 9 }, (_, index) => ({ source: `samples[${index}].body.diagnostics[0]`, marker: "sqlstate" })) } },
    ])("rejects $name while preserving the surrounding saved analysis", ({ change }) => {
        render(<><RootCauseAssessment value={{ ...hypothesis, ...change }} /><LLMAssessment analysis={analysisFixture} /></>, { initialEntries: ["/ui"] });
        expect(screen.getByRole("status")).toHaveTextContent("invalid or unsupported"); expect(screen.getByText(analysisFixture.description)).toBeInTheDocument();
    });
    it.each(["\u0000", "\u000B", "\u000C", "\u001B", "\u007F", "\u0085", "\u009F"])("rejects forbidden control character %j in a summary", control => {
        show({ ...hypothesis, summary: `Observed${control}marker` }); expect(screen.getByRole("status")).toHaveTextContent("invalid or unsupported");
    });
    it.each([
        { evidence: [{ source: "candidate_response\u0000.body.diagnostics[0]", marker: "sqlstate" }] },
        { evidence: [{ source: "candidate_response.body.diagnostics[0]", marker: "sql\u001Bstate" }] },
        { limitations: ["advisory_only\u0085"] },
    ])("rejects control characters in citations and limitations without exposing partial advice", change => {
        show({ ...hypothesis, ...change }); expect(screen.getByRole("status")).toHaveTextContent("invalid or unsupported"); expect(block()).not.toHaveTextContent("Unverified hypothesis");
    });
    it.each([
        null, { schema_version: 2 }, { ...hypothesis, advisory: false }, { ...hypothesis, confidence: -0.1 },
        { ...hypothesis, confidence: 1.1 }, { ...hypothesis, confidence: NaN }, { ...hypothesis, summary: "я".repeat(1025) },
        { ...hypothesis, category: "future_cause" }, { ...hypothesis, evidence: [null] }, { ...hypothesis, limitations: [null] },
        { ...unknown, confidence: 0.5 }, { ...unknown, state: "hypothesis" }, { ...unknown, evidence: hypothesis.evidence },
    ])("shows malformed or unsupported advice as unavailable without crashing the rest of the analysis", value => {
        render(<><RootCauseAssessment value={value} /><LLMAssessment analysis={analysisFixture} /></>, { initialEntries: ["/ui"] });
        expect(screen.getByRole("status")).toHaveTextContent("invalid or unsupported"); expect(screen.getByText(analysisFixture.description)).toBeInTheDocument();
    });
});

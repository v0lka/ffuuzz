import { describe, expect, it } from "vitest";
import { render, screen, within } from "@/test/test-utils";
import { ReproductionResult } from "@/components/ReproductionResult";
import { reproductionFixture as result } from "@/test/campaign-run-fixtures";

describe("last reproduction attempt", () => {
    it("explains an inconclusive result without reporting a negative reproduction", () => {
        render(<ReproductionResult status="INCONCLUSIVE" attemptId="attempt-1" result={result} />, { initialEntries: ["/ui"] });
        expect(screen.getByRole("status")).toHaveTextContent("not enough comparable control observations");
        expect(screen.getByRole("status")).toHaveTextContent("does not mean the finding failed to reproduce");
        const section = screen.getByRole("region", { name: "Last reproduction attempt" });
        expect(section).toHaveTextContent("Attempt: attempt-1"); expect(section).toHaveTextContent("separate from the main campaign-run counters");
        const table = within(section).getByRole("table", { name: "Last reproduction measurements" });
        expect(table).toHaveTextContent("Control before"); expect(table).toHaveTextContent("Transport failed"); expect(table).toHaveTextContent("Not received"); expect(table).toHaveTextContent("500"); expect(table).toHaveTextContent("8 ms");
        expect(within(table).getByText("bbbbbbbbbbbb…")).toHaveAttribute("title", "b".repeat(64));
        expect(within(table).getByText("No")).toBeInTheDocument(); expect(within(table).getAllByText("Not recorded")).toHaveLength(2);
    });
    it("supports inconclusive historical status without fabricated measurements", () => {
        render(<ReproductionResult status="INCONCLUSIVE" />, { initialEntries: ["/ui"] });
        expect(screen.getByRole("status")).toHaveTextContent("Inconclusive"); expect(screen.getByText("No measurements are available for this attempt.")).toBeInTheDocument();
        expect(screen.queryByText("0")).not.toBeInTheDocument();
    });
    it("withholds previous measurements while the new attempt is pending", () => {
        render(<ReproductionResult status="RUNNING" attemptId="previous-attempt" result={result} />, { initialEntries: ["/ui"] });
        expect(screen.getByRole("status")).toHaveTextContent("new reproduction attempt is in progress");
        expect(screen.queryByRole("table")).not.toBeInTheDocument(); expect(screen.queryByText("Attempt: previous-attempt")).not.toBeInTheDocument();
    });
    it("preserves zero observations and missing sample details as distinct states", () => {
        render(<ReproductionResult status="FAILED" result={{ verdict: "incomplete", runs: 3, completed_runs: 0, matched_runs: 0, healthy_controls: 0, error_code: "STATISTICS_UNAVAILABLE" }} />, { initialEntries: ["/ui"] });
        expect(screen.getAllByText("0")).toHaveLength(3); expect(screen.getByText("No individual measurements were recorded for this attempt.")).toBeInTheDocument();
        expect(screen.getByText(/measurements could not be saved completely/)).toBeInTheDocument();
    });
    it("does not render new receipt UI for legacy findings without measurements", () => {
        render(<ReproductionResult status="NOT_REPRODUCED" />, { initialEntries: ["/ui"] });
        expect(screen.queryByRole("region")).not.toBeInTheDocument();
    });
});

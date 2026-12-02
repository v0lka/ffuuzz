import { describe, expect, it } from "vitest";
import { render, screen, within } from "@testing-library/react";
import { FindingObservationSummary } from "../FindingObservationSummary";
import { FindingReviewSummary } from "../FindingReviewSummary";
import { evidenceFixture } from "@/test/finding-fixtures";

describe("source-aware finding summary", () => {
    it("never promotes a historical response to a live control or infers a minimized candidate response", () => {
        render(<FindingObservationSummary evidence={{ ...evidenceFixture, samples: [] }} finding={{ minimized: true, mutation_type: "json:string_mutation" }} />);
        expect(screen.getByText(/No live control measurements are available/)).toBeVisible();
        expect(screen.getByText(/No live candidate measurements/)).toBeVisible();
        expect(screen.getByText("Unavailable for this saved case")).toBeVisible();
        expect(screen.getByText(/Original and minimized observations retain their own sources/)).toBeVisible();
        expect(within(screen.getByRole("region", { name: "Evidence limitations" })).getByText("capture_truncated")).toBeVisible();
        expect(screen.queryByText(/HTTP 500/)).not.toBeInTheDocument();
    });
    it("counts source-labelled live samples without turning them into a vulnerability verdict", () => {
        render(<FindingObservationSummary evidence={evidenceFixture} />);
        expect(screen.getByText("1 control · 1 candidate")).toBeVisible();
        expect(screen.queryByText(/No live control measurements/)).not.toBeInTheDocument();
    });
    it("retains unavailable trials without counting unreached, cancelled or empty responses as measurements", () => {
        const empty = { state: "not_captured", captured_bytes: 0, truncated: false };
        const samples = [
            { source: "proof.0", run: 1, role: "control_before", outcome: "unreached", duration_ms: 0, body: empty },
            { source: "proof.1", run: 1, role: "candidate", outcome: "cancelled", duration_ms: 0, body: empty },
            { source: "proof.2", run: 2, role: "control_after", outcome: "response", status: 0, duration_ms: 0, body: empty },
        ];
        render(<FindingObservationSummary evidence={{ ...evidenceFixture, samples }} />);
        expect(screen.getByText("0 control · 0 candidate")).toBeVisible();
        expect(screen.getByText(/No live control measurements are available/)).toBeVisible();
        expect(screen.getByText(/No live candidate measurements/)).toBeVisible();
    });
});

describe("latest human review summary", () => {
    it("keeps zero, absent priority, unknown and no review distinct", () => {
        const { rerender } = render(<FindingReviewSummary review={{ revision: 1, label: "true_positive", priority: 0 }} />);
        expect(screen.getByText("Human priority: 0 — Lowest")).toBeVisible();
        rerender(<FindingReviewSummary review={{ revision: 2, label: "true_positive" }} />);
        expect(screen.getByText("Human priority: Not labeled")).toBeVisible();
        rerender(<FindingReviewSummary review={{ revision: 3, label: "unknown" }} />);
        expect(screen.getByText("Unknown")).toBeVisible();
        rerender(<FindingReviewSummary review={undefined} />);
        expect(screen.getByText("Not reviewed")).toBeVisible();
        expect(screen.queryByText("Unknown")).not.toBeInTheDocument();
    });
});

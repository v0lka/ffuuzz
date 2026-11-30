import { describe, it, expect } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";
import { RateChart, HistogramChart } from "@/components/MetricCharts";

describe("Campaign metric plots", () => {
    it("breaks the persisted series at unavailable measurements instead of interpolating zero", () => {
        const { container } = render(<RateChart title="Tests/sec" points={[{ at: "2026-10-16T10:00:00Z", value: 3 }, { at: "2026-10-16T10:00:02Z", value: null }, { at: "2026-10-16T10:00:04Z", value: 7 }]} />);
        expect(container.querySelector("path")?.getAttribute("d")?.match(/M/g)).toHaveLength(2);
        expect(screen.getByText("Unavailable")).toBeInTheDocument();
        expect(container.querySelectorAll("circle")).toHaveLength(2);
    });
    it("supports keyboard inspection and supplies an accessible data table", () => {
        const { container } = render(<RateChart title="Findings/sec" points={[{ at: "2026-10-16T10:00:00Z", value: 2 }, { at: "2026-10-16T10:00:04Z", value: 4 }]} />);
        fireEvent.focus(container.querySelector("circle")!);
        expect(screen.getByText(/· 2\/sec/)).toBeInTheDocument();
        expect(screen.getByRole("img", { name: "Findings/sec" })).toBeInTheDocument();
        expect(screen.getByRole("table", { name: "Findings/sec samples", hidden: true })).toBeInTheDocument();
    });
    it("shows missing measurements without drawing a fabricated series", () => {
        const { container } = render(<RateChart title="Tests/sec" points={[{ at: "invalid", value: 1 }, { at: "2026-10-16T10:00:00Z", value: null }]} />);
        expect(screen.getByText("No measured samples available.")).toBeInTheDocument();
        expect(container.querySelector("svg")).toBeNull();
    });
    it("renders an actual zero sample and a single-point chart", () => {
        const { container } = render(<RateChart title="Tests/sec" points={[{ at: "2026-10-16T10:00:00Z", value: 0 }]} />);
        expect(container.querySelector("circle")).toBeInTheDocument();
        expect(container.innerHTML).not.toContain("NaN");
    });
    it("preserves fixed empty histogram buckets and measured counts", () => {
        render(<HistogramChart title="HTTP status" bins={[{ label: "2xx", count: 0 }, { label: "5xx", count: 4 }]} />);
        expect(screen.getByRole("row", { name: "2xx 0" })).toBeInTheDocument();
        expect(screen.getByRole("row", { name: "5xx 4" })).toBeInTheDocument();
        expect(screen.queryByText(/No observations/)).not.toBeInTheDocument();
    });
});

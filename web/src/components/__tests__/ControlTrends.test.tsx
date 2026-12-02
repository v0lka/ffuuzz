import { describe, expect, it } from "vitest";
import { render as renderWithProviders, screen, within } from "@/test/test-utils";
import { ControlTrends } from "@/components/ControlTrends";
import type { ControlTrends as Trends } from "@/types/trends";
const render = (ui: Parameters<typeof renderWithProviders>[0]) => renderWithProviders(ui, { initialEntries: ["/ui"] });

// Warmup and operational signals remain separate from confirmed anomaly findings.
const data: Trends = { enabled: true, method: "ewma", alpha: 0.2, warmup: 12, epoch: 1, observations: 100, ignored: 3, dropped_scopes: 1, signals: 2, recoveries: 1, scopes: [{ scope: "a".repeat(64), samples: 20, phase: "monitoring", baseline_ms: 10, baseline_stddev_ms: 2, baseline_error_rate: 0, latency_ewma_ms: 40, error_ewma: 0.5, latency_limit_ms: 25, error_limit: 0.2, latency_active: true, errors_active: true }] };
describe("Control request trends", () => {
    it("renders EWMA baselines, limits and active operational signals with no finding actions", () => {
        render(<ControlTrends trends={data} />);
        expect(screen.getByText(/not findings or confirmed vulnerabilities/)).toHaveTextContent("Monitoring adds no traffic");
        expect(screen.getByText(/α 0.2/)).toHaveTextContent("epoch 1");
        expect(screen.getByText("Latency signal")).toBeInTheDocument(); expect(screen.getByText("Error-rate signal")).toBeInTheDocument();
        expect(screen.getByText("40.0 ms / 25.0 ms")).toBeInTheDocument(); expect(screen.getByText("50.0% / 20.0%")).toBeInTheDocument();
        expect(screen.queryByRole("button")).not.toBeInTheDocument(); expect(screen.queryByRole("link")).not.toBeInTheDocument();
    });
    it("shows fresh warmup after an epoch change without stale baseline values", () => {
        const view = render(<ControlTrends trends={data} />);
        view.rerender(<ControlTrends trends={{ ...data, epoch: 2, scopes: [{ ...data.scopes![0]!, phase: "warming", samples: 2 }] }} />);
        expect(screen.getByText(/epoch 2/)).toBeInTheDocument(); expect(screen.getByText("warming · 2/12")).toBeInTheDocument();
        expect(screen.queryByText("Latency signal")).not.toBeInTheDocument(); expect(screen.queryByText(/40.0 ms/)).not.toBeInTheDocument();
        expect(screen.getAllByText("Unavailable")).toHaveLength(4);
        expect(within(screen.getByText("Observations").parentElement!).getByText("100")).toBeInTheDocument();
    });
    it("handles missing, disabled and empty observations without claiming zero latency", () => {
        const view = render(<ControlTrends />); expect(screen.queryByRole("region")).not.toBeInTheDocument();
        view.rerender(<ControlTrends trends={{ ...data, enabled: false }} />); expect(screen.getByText("Control trend monitoring is inactive.")).toBeInTheDocument();
        view.rerender(<ControlTrends trends={{ ...data, scopes: null }} />); expect(screen.getByText(/Waiting for control observations/)).toBeInTheDocument(); expect(screen.queryByRole("table")).not.toBeInTheDocument();
    });
});

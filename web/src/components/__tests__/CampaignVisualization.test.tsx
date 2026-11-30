import { describe, it, expect } from "vitest";
import { render, screen, fireEvent, within } from "@testing-library/react";
import { VisualizationSnapshot } from "@/components/CampaignVisualization";
import { endpointFixture, visualizationFixture } from "@/test/visualization-fixtures";

describe("Persisted campaign visualization", () => {
    it("shows unavailable legacy history without manufacturing zeros or seed coverage", () => {
        render(<VisualizationSnapshot snapshot={visualizationFixture({ available: false })} />);
        expect(screen.getByText(/Visualization unavailable/)).toBeInTheDocument();
        expect(screen.queryByRole("figure")).not.toBeInTheDocument();
        expect(screen.queryByRole("region", { name: "Endpoint coverage" })).not.toBeInTheDocument();
    });
    it("renders persisted rates, distributions and explicit retention limits", () => {
        render(<VisualizationSnapshot snapshot={visualizationFixture({ history_truncated: true, endpoints_truncated: true })} />);
        expect(screen.getByText(/History truncated/)).toBeInTheDocument();
        expect(screen.getByText(/Endpoint coverage is truncated/)).toBeInTheDocument();
        expect(screen.getByRole("figure", { name: "Tests/sec" })).toHaveTextContent("3/sec");
        expect(screen.getByRole("figure", { name: "Findings/sec" })).toHaveTextContent("0.5/sec");
        expect(screen.getByRole("table", { name: "HTTP status distribution histogram" })).toHaveTextContent("500");
        expect(screen.getByText(/Mean complete-read latency: 12.0 ms/)).toBeInTheDocument();
        expect(screen.getByText(/HTTP status counts use received response headers, including failed or truncated body reads/)).toBeInTheDocument();
    });
    it("keeps unsent inventory distinct from tested coverage in both tree and table", () => {
        render(<VisualizationSnapshot snapshot={visualizationFixture({ endpoints: [endpointFixture, { ...endpointFixture, method: "POST", requests_sent: 0, mutations_applied: 0, findings: 0, errors: 0 }] })} />);
        expect(screen.getByText(/1 \/ 2 retained endpoints tested/)).toBeInTheDocument();
        expect(screen.getByText("· Not sent")).toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Table" }));
        const table = screen.getByRole("table", { name: "Endpoint coverage counts" });
        expect(within(table).getByRole("row", { name: /POST.*Not sent 0 0 0 0/ })).toBeInTheDocument();
        fireEvent.change(screen.getByLabelText("Filter endpoints"), { target: { value: "POST" } });
        expect(within(table).queryByText("GET /items/{_}")).not.toBeInTheDocument();
    });
    it("does not show an average latency without measured response reads", () => {
        render(<VisualizationSnapshot snapshot={visualizationFixture({ latency_samples: 0, latency_sum_ms: 0 })} />);
        expect(screen.getByText(/Mean latency unavailable/)).toBeInTheDocument();
    });
    it("rejects unsupported snapshot versions instead of interpreting them", () => {
        render(<VisualizationSnapshot snapshot={visualizationFixture({ version: 2 })} />);
        expect(screen.getByText(/Unsupported visualization version/)).toBeInTheDocument();
    });
});

import { describe, expect, it } from "vitest";
import { render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { AutopilotPlanView, AutopilotRoleCards } from "@/components/AutopilotWorkspace";
import { autopilotFixture, autopilotScopeID } from "@/test/autopilot-fixtures";

function reportingSnapshot() {
    const snapshot = autopilotFixture();
    snapshot.task.plan_version = 2;
    snapshot.task.state = "running";
    const recon = { ...snapshot.steps[0]!, status: "completed" };
    const reporter = { id: "88888888-8888-4888-8888-888888888888", role: "reporter", objective: "Report saved facts", depends_on: [], required: false, status: "pending" };
    snapshot.steps = [recon, reporter];
    snapshot.plans.push({ version: 2, constraints_ref: autopilotScopeID, steps: [recon, reporter] });
    snapshot.delegations = [{ id: "99999999-9999-4999-8999-999999999999", step_id: recon.id, plan_version: 1, status: "completed", cleanup_pending: false, result: { schema_version: 1, outcome: "ready", summary: "Saved Recon result from the retained step", data: {}, limitations: ["Only saved metadata was inspected"], questions: [] } }];
    return snapshot;
}

describe("Autopilot retained step presentation", () => {
    it("keeps completed Recon visible after the host adds a Reporter plan", () => {
        render(<MemoryRouter><AutopilotRoleCards snapshot={reportingSnapshot()} /></MemoryRouter>);
        expect(within(screen.getByRole("article", { name: "Recon role" })).getByRole("status")).toHaveTextContent("Ready");
    });
    it("shows the result and its limitations for an unchanged step in a later plan", () => {
        render(<MemoryRouter><AutopilotPlanView snapshot={reportingSnapshot()} /></MemoryRouter>);
        expect(screen.getByText("Saved Recon result from the retained step")).toBeInTheDocument();
        expect(screen.getByText("Only saved metadata was inspected")).toBeInTheDocument();
    });
    it("does not call a new pending same-role step completed because an earlier step completed", () => {
        const snapshot = reportingSnapshot();
        const pending = { ...snapshot.steps[0]!, id: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", status: "pending" };
        snapshot.steps.push(pending);
        snapshot.plans[1]!.steps.push(pending);
        render(<MemoryRouter><AutopilotRoleCards snapshot={snapshot} /></MemoryRouter>);
        expect(within(screen.getByRole("article", { name: "Recon role" })).getByRole("status")).toHaveTextContent("Waiting");
    });
    it("keeps owned cleanup visible across a plan revision", () => {
        const snapshot = reportingSnapshot();
        snapshot.delegations[0]!.cleanup_pending = true;
        render(<MemoryRouter><AutopilotRoleCards snapshot={snapshot} /></MemoryRouter>);
        expect(within(screen.getByRole("article", { name: "Recon role" })).getByRole("status")).toHaveTextContent("Finishing work");
    });
});

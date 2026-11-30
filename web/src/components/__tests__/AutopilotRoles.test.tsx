import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { AutopilotRoleCards } from "@/components/AutopilotRoles";
import { autopilotFixture, autopilotTimestamp } from "@/test/autopilot-fixtures";

function workingSnapshot(role = "recon") {
    const snapshot = autopilotFixture();
    snapshot.task.state = "running";
    snapshot.steps[0]!.role = role; snapshot.steps[0]!.status = "running";
    snapshot.plans[0]!.steps = [{ ...snapshot.steps[0]! }];
    snapshot.delegations = [{ id: "child", step_id: snapshot.steps[0]!.id, plan_version: 1, status: "running", cleanup_pending: false }];
    snapshot.turns = [{ id: "turn", status: "running", reply: "", started_at: autopilotTimestamp, finished_at: "0001-01-01T00:00:00Z" }];
    return snapshot;
}

describe("Autopilot focus", () => {
    it("freezes Planner elapsed time when live observation is interrupted", () => {
        vi.useFakeTimers();
        try {
            vi.setSystemTime(new Date("2026-11-02T12:00:10Z"));
            const snapshot = workingSnapshot();
            snapshot.turns[0]!.started_at = "2026-11-02T12:00:00Z";
            snapshot.task.updated_at = "2026-11-02T12:00:04Z";
            const view = render(<AutopilotRoleCards snapshot={snapshot} live={false} />);
            fireEvent.click(screen.getByRole("button", { name: "Inspect Planner" }));
            expect(screen.getByText("Saved Planner turn")).toBeVisible();
            expect(screen.getByText("4s")).toBeVisible();
            expect(vi.getTimerCount()).toBe(0);
            view.unmount();
        } finally { vi.useRealTimers(); }
    });
    it("keeps one static portrait while role selection and activity remain independent", () => {
        const view = render(<AutopilotRoleCards snapshot={workingSnapshot()} />);
        const focus = screen.getByRole("region", { name: "Role focus" });
        const recon = screen.getByRole("article", { name: "Recon role" });
        const reporter = screen.getByRole("article", { name: "Reporter role" });
        expect(document.querySelectorAll('[data-avatar-state]')).toHaveLength(1);
        expect(focus.querySelector('[data-avatar-animation="analyzing"]')).toBeNull();
        expect(recon.querySelector('[data-working="true"]')).not.toBeNull();
        expect(reporter.querySelector('[data-avatar-animation="analyzing"]')).toBeNull();
        fireEvent.click(screen.getByRole("button", { name: "Inspect Reporter" }));
        expect(focus.querySelector('[data-avatar-animation="analyzing"]')).toBeNull();
        expect(within(recon).getByText("Working")).toBeVisible();
        fireEvent.click(screen.getByRole("button", { name: "Follow activity" }));
        expect(within(focus).getByRole("heading", { name: "Recon" })).toBeVisible();
        const stopped = workingSnapshot();
        stopped.stop_requested = true;
        view.rerender(<AutopilotRoleCards snapshot={stopped} />);
        expect(within(focus).getByText("Stopping")).toBeVisible();
        expect(document.querySelector('[data-avatar-animation="analyzing"]')).toBeNull();
    });
    it.each(["needs_input", "partial", "completed", "failed", "unknown", "settling", "waiting"])("retains one portrait and shows a role becoming %s", state => {
        const snapshot = workingSnapshot();
        snapshot.turns = [];
        const view = render(<AutopilotRoleCards snapshot={snapshot} />);
        fireEvent.click(screen.getByRole("button", { name: "Inspect Recon" }));
        expect(document.querySelectorAll('[data-avatar-state]')).toHaveLength(1);
        const next = structuredClone(snapshot);
        if (state === "waiting") {
            next.delegations = [];
            next.steps[0]!.status = "pending";
        } else if (state === "settling") {
            next.delegations[0]!.cleanup_pending = true;
        } else {
            next.steps[0]!.status = state;
            next.delegations[0]!.status = state;
            if (["needs_input", "partial", "completed"].includes(state)) {
                next.delegations[0]!.status = "completed";
                next.delegations[0]!.result = { schema_version: 1, outcome: state === "completed" ? "ready" : state, summary: "Saved result", data: {}, limitations: [], questions: [] };
            }
        }
        next.plans[0]!.steps = [{ ...next.steps[0]! }];
        view.rerender(<AutopilotRoleCards snapshot={next} />);
        const focus = screen.getByRole("region", { name: "Role focus" });
        expect(focus.querySelector("svg")).toHaveAttribute("data-avatar-state", state);
        expect(document.querySelector('[data-avatar-animation="analyzing"]')).toBeNull();
        expect(document.querySelectorAll('[data-avatar-variant="failed"]')).toHaveLength(state === "failed" ? 1 : 0);
        view.rerender(<AutopilotRoleCards snapshot={snapshot} />);
        expect(document.querySelectorAll('[data-avatar-animation="analyzing"]')).toHaveLength(0);
        expect(document.querySelector('[data-avatar-variant="failed"]')).toBeNull();
    });
    it("shows a saved Planner failure in its card and focus without marking other roles failed", () => {
        const snapshot = autopilotFixture();
        snapshot.turns = [{ id: "failed-turn", status: "failed", reply: "", started_at: autopilotTimestamp, finished_at: autopilotTimestamp, failure: { code: "MODEL_UNAVAILABLE", message: "Model unavailable", retryable: true } }];
        render(<AutopilotRoleCards snapshot={snapshot} />);
        const focus = screen.getByRole("region", { name: "Role focus" });
        expect(within(focus).getByText("Failed")).toBeVisible();
        expect(within(focus).getByText("MODEL_UNAVAILABLE: Model unavailable")).toBeVisible();
        expect(focus.querySelector('[data-avatar-variant="failed"]')).not.toBeNull();
        expect(within(screen.getByRole("article", { name: "Planner role" })).getByText("Failed")).toBeVisible();
        fireEvent.click(screen.getByRole("button", { name: "Inspect Recon" }));
        expect(focus.querySelector('[data-avatar-variant="failed"]')).toBeNull();
        expect(within(screen.getByRole("article", { name: "Planner role" })).getByText("Failed")).toBeVisible();
    });
    it("follows activity, allows local inspection and resumes automatic focus without requests", () => {
        const fetcher = vi.spyOn(globalThis, "fetch");
        const view = render(<AutopilotRoleCards snapshot={workingSnapshot()} />);
        expect(within(screen.getByRole("region", { name: "Role focus" })).getByRole("heading", { name: "Recon" })).toBeVisible();
        fireEvent.click(screen.getByRole("button", { name: "Inspect Reporter" }));
        view.rerender(<AutopilotRoleCards snapshot={workingSnapshot("triage")} />);
        expect(within(screen.getByRole("region", { name: "Role focus" })).getByRole("heading", { name: "Reporter" })).toBeVisible();
        fireEvent.click(screen.getByRole("button", { name: "Follow activity" }));
        expect(within(screen.getByRole("region", { name: "Role focus" })).getByRole("heading", { name: "Triage" })).toBeVisible();
        expect(fetcher).not.toHaveBeenCalled();
        fetcher.mockRestore();
    });
    it("keeps manual selection scoped to the current task", () => {
        const snapshot = workingSnapshot();
        const view = render(<AutopilotRoleCards snapshot={snapshot} />);
        fireEvent.click(screen.getByRole("button", { name: "Inspect Reporter" }));
        view.rerender(<AutopilotRoleCards snapshot={{ ...snapshot, task: { ...snapshot.task, id: "another-task" } }} />);
        expect(within(screen.getByRole("region", { name: "Role focus" })).getByRole("heading", { name: "Recon" })).toBeVisible();
    });
    it("supports keyboard inspection and renders retained result text inertly", async () => {
        const snapshot = workingSnapshot();
        const text = '<img src=x onerror="alert(1)">';
        snapshot.delegations[0]!.status = "completed"; snapshot.steps[0]!.status = "completed";
        snapshot.delegations[0]!.result = { schema_version: 1, outcome: "ready", summary: text, data: {}, limitations: [], questions: [] };
        render(<AutopilotRoleCards snapshot={snapshot} />);
        const button = screen.getByRole("button", { name: "Inspect Recon" }); button.focus();
        await userEvent.setup().keyboard("{Enter}");
        const focus = screen.getByRole("region", { name: "Role focus" });
        expect(within(focus).getByText(text)).toBeVisible();
        expect(document.querySelector("img[src=x]")).toBeNull();
        expect(screen.getByText("Manual view")).toBeVisible();
        expect(localStorage.length).toBe(0); expect(sessionStorage.length).toBe(0);
    });
});

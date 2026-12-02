import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, within } from "@/test/test-utils";
import { ApplicationActivity } from "@/components/ApplicationActivity";
import { AutopilotRoleCards } from "@/components/AutopilotRoles";
import { WorkProgress } from "@/components/WorkProgress";
import { ObservedActivityProvider } from "@/hooks/observedActivity";
import { autopilotFixture } from "@/test/autopilot-fixtures";

vi.mock("@/hooks/queries", () => ({ useHealth: vi.fn() }));
vi.mock("@/hooks/trafficActivity", () => ({ useTrafficActivity: vi.fn() }));
import { useHealth } from "@/hooks/queries";
import { useTrafficActivity } from "@/hooks/trafficActivity";

const route = { initialEntries: ["/ui/campaigns/campaign-1?tab=analysis"] };
beforeEach(() => {
    vi.mocked(useHealth).mockReturnValue({ data: { status: "ok" }, isLoading: false, isError: false, dataUpdatedAt: Date.now() } as ReturnType<typeof useHealth>);
    vi.mocked(useTrafficActivity).mockReturnValue({ data: [], isLoading: false, isError: false } as unknown as ReturnType<typeof useTrafficActivity>);
});

describe("Observed application activity", () => {
    it("combines existing observations without starting requests and retains the exact source view", () => {
        const fetcher = vi.spyOn(globalThis, "fetch");
        try {
            render(<ObservedActivityProvider><ApplicationActivity/><WorkProgress label="Analyzing findings" phase="active"/></ObservedActivityProvider>, route);
            fireEvent.click(screen.getByLabelText("Application status: Analyzing findings"));
            expect(screen.getByRole("link", { name: "Analyzing findings" })).toHaveAttribute("href", "/ui/campaigns/campaign-1?tab=analysis");
            expect(screen.getByText(/not a complete background task list/)).toBeVisible();
            expect(fetcher).not.toHaveBeenCalled();
        } finally { fetcher.mockRestore(); }
    });

    it("does not turn failed observation into an idle or successful state", () => {
        vi.mocked(useTrafficActivity).mockReturnValue({ data: [], isLoading: false, isError: true } as unknown as ReturnType<typeof useTrafficActivity>);
        render(<ObservedActivityProvider><ApplicationActivity/></ObservedActivityProvider>, route);
        expect(screen.getByLabelText("Application status: Activity updates unavailable")).toBeVisible();
        expect(screen.queryByText("No activity observed")).toBeNull();
    });

    it("keeps a frozen working snapshot static and labels it as saved", () => {
        render(<ObservedActivityProvider><ApplicationActivity/><WorkProgress label="Running checks" phase="active" asOf="2026-11-30T10:00:00Z"/></ObservedActivityProvider>, route);
        expect(screen.getByLabelText("Application status: Saved: Running checks")).toBeVisible();
        expect(document.querySelector('.ff-activity-sparkle.is-working')).toBeNull();
    });

    it("does not claim idle when initial reads are paused without data", () => {
        vi.mocked(useHealth).mockReturnValue({ data: undefined, isLoading: false, isError: false } as unknown as ReturnType<typeof useHealth>);
        vi.mocked(useTrafficActivity).mockReturnValue({ data: undefined, isLoading: false, isError: false } as unknown as ReturnType<typeof useTrafficActivity>);
        render(<ObservedActivityProvider><ApplicationActivity/></ObservedActivityProvider>, route);
        expect(screen.getByLabelText("Application status: Connection not confirmed")).toBeVisible();
        expect(screen.queryByText("No activity observed")).toBeNull();
    });

    it("keeps task query parameters when a question links to the conversation", () => {
        const snapshot = autopilotFixture();
        snapshot.task.state = "waiting_user";
        snapshot.steps[0]!.status = "needs_input";
        snapshot.plans[0]!.steps = [{ ...snapshot.steps[0]! }];
        snapshot.delegations = [{ id: "child", step_id: snapshot.steps[0]!.id, plan_version: 1, status: "completed", cleanup_pending: false, result: { schema_version: 1, outcome: "needs_input", summary: "A question is saved", data: {}, questions: [], limitations: [] } }];
        const source = `/autopilot/${snapshot.task.id}?report=saved-report`;
        render(<ObservedActivityProvider><ApplicationActivity/><AutopilotRoleCards snapshot={snapshot}/></ObservedActivityProvider>, {initialEntries:[`/ui${source}`]});
        fireEvent.click(screen.getByLabelText("Application status: Autopilot · Needs input"));
        expect(screen.getByRole("link", {name:"Autopilot · Needs input"})).toHaveAttribute("href", `/ui${source}#task-workspace`);
    });

    it("removes an unmounted observation without claiming all background work stopped", () => {
        const view = render(<ObservedActivityProvider><ApplicationActivity/><WorkProgress label="Running checks" phase="active"/></ObservedActivityProvider>, route);
        expect(screen.getByLabelText("Application status: Running checks")).toBeVisible();
        view.rerender(<ObservedActivityProvider><ApplicationActivity/></ObservedActivityProvider>);
        expect(screen.getByLabelText("Application status: No activity observed")).toBeVisible();
        fireEvent.click(screen.getByLabelText("Application status: No activity observed"));
        expect(screen.getByText(/Other work may still be running/)).toBeVisible();
    });

    it("keeps global Autopilot activity independent of inspected role and stops sparkling for saved data", () => {
        const snapshot = autopilotFixture();
        const view = render(<ObservedActivityProvider><ApplicationActivity/><AutopilotRoleCards snapshot={snapshot}/></ObservedActivityProvider>, route);
        expect(screen.getByLabelText("Application status: Autopilot · Plan ready")).toBeVisible();
        expect(within(screen.getByRole("article", { name: "Planner role" })).getByText("Idle")).toBeVisible();
        snapshot.task.state = "running";
        snapshot.steps[0]!.role = "fuzzer";
        snapshot.steps[0]!.status = "running";
        snapshot.plans[0]!.steps = [{ ...snapshot.steps[0]! }];
        snapshot.delegations = [{ id: "child", step_id: snapshot.steps[0]!.id, plan_version: 1, status: "running", cleanup_pending: false }];
        view.rerender(<ObservedActivityProvider><ApplicationActivity/><AutopilotRoleCards snapshot={snapshot}/></ObservedActivityProvider>);
        expect(screen.getByLabelText("Application status: Autopilot · Running checks")).toBeVisible();
        expect(document.querySelector('.ff-activity-sparkle.is-working')).not.toBeNull();
        fireEvent.click(screen.getByRole("button", { name: "Inspect Planner" }));
        expect(within(screen.getByRole("region", { name: "Role focus" })).getByText("Idle")).toBeVisible();
        expect(screen.getByLabelText("Application status: Autopilot · Running checks")).toBeVisible();
        expect(document.querySelectorAll('[data-avatar-state]')).toHaveLength(1);
        expect(document.querySelector('[data-avatar-animation]')).toBeNull();
        view.rerender(<ObservedActivityProvider><ApplicationActivity/><AutopilotRoleCards snapshot={snapshot} live={false}/></ObservedActivityProvider>);
        expect(screen.getByLabelText("Application status: Autopilot · Saved state")).toBeVisible();
        expect(within(screen.getByRole("region", { name: "Role focus" })).getByText("Saved: Idle")).toBeVisible();
        expect(document.querySelector('.ff-activity-sparkle.is-working')).toBeNull();
        expect(screen.getByText(/Current activity is not confirmed/)).toBeVisible();
    });

    it("does not present a failed Planner update as a prepared plan", () => {
        const snapshot = autopilotFixture();
        snapshot.turns = [{ id: "failed-update", status: "failed", reply: "", started_at: snapshot.task.updated_at, finished_at: snapshot.task.updated_at, failure: { code: "MODEL_UNAVAILABLE", message: "Model unavailable", retryable: true } }];
        render(<ObservedActivityProvider><ApplicationActivity/><AutopilotRoleCards snapshot={snapshot}/></ObservedActivityProvider>, route);
        expect(screen.getByLabelText("Application status: Autopilot · Failed")).toBeVisible();
        expect(screen.queryByText("Autopilot · Plan ready")).toBeNull();
    });
});

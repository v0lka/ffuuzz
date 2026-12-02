import { describe, expect, it } from "vitest";
import { autopilotFixture } from "@/test/autopilot-fixtures";
import { autopilotRolePresentation, automaticAutopilotRole } from "@/utils/autopilotRoles";

function finishedRole(outcome = "ready") {
    const snapshot = autopilotFixture();
    snapshot.task.state = "running";
    snapshot.steps[0]!.status = outcome === "ready" ? "completed" : outcome;
    snapshot.delegations = [{ id: "zz-result", step_id: snapshot.steps[0]!.id, plan_version: 1, status: snapshot.steps[0]!.status, cleanup_pending: false, result: { schema_version: 1, outcome, summary: "Retained summary", data: {}, limitations: [], questions: [] } }];
    return snapshot;
}

describe("Autopilot role snapshot projection", () => {
    it.each([["ready", "completed"], ["partial", "partial"], ["needs_input", "needs_input"]])("distinguishes %s result from a ready role", (outcome, expected) => {
        expect(autopilotRolePresentation(finishedRole(outcome), "recon").state).toBe(expected);
    });
    it("does not reuse predecessor success for a new pending same-role step", () => {
        const snapshot = finishedRole();
        const next = { ...snapshot.steps[0]!, id: "next-step", status: "pending" };
        snapshot.steps.push(next); snapshot.plans[0]!.steps.push(next);
        expect(autopilotRolePresentation(snapshot, "recon").state).toBe("waiting");
        snapshot.plans[0]!.steps = [next];
        expect(autopilotRolePresentation(snapshot, "recon").latest?.historical).toBe(true);
    });
    it("uses completion events rather than UUID order for the last retained result", () => {
        const snapshot = finishedRole();
        const next = { ...snapshot.steps[0]!, id: "next-step", status: "completed" };
        snapshot.steps.push(next); snapshot.plans[0]!.steps.push(next);
        snapshot.delegations.push({ ...snapshot.delegations[0]!, id: "aa-newer", step_id: next.id, result: { ...snapshot.delegations[0]!.result!, summary: "Newer saved result" } });
        snapshot.events = [{ seq: 10, revision: 10, kind: "delegation_completed", entity_id: "zz-result", at: "2026-10-29T00:00:00Z" }, { seq: 11, revision: 11, kind: "delegation_completed", entity_id: "aa-newer", at: "2026-10-29T00:00:01Z" }];
        expect(autopilotRolePresentation(snapshot, "recon").latest?.summary).toBe("Newer saved result");
        snapshot.events = [];
        expect(autopilotRolePresentation(snapshot, "recon")).toMatchObject({ latest: undefined, resultOrderUnknown: true });
    });
    it("keeps predecessor cleanup visible after a continuation and Stop", () => {
        const snapshot = finishedRole("needs_input");
        snapshot.steps[0]!.continued_by_step_id = "continued-step";
        const next = { ...snapshot.steps[0]!, id: "continued-step", continued_by_step_id: undefined, status: "pending" };
        snapshot.steps.push(next); snapshot.plans[0]!.steps.push(next);
        expect(autopilotRolePresentation(snapshot, "recon").state).toBe("waiting");
        snapshot.delegations[0]!.cleanup_pending = true;
        expect(autopilotRolePresentation(snapshot, "recon").state).toBe("settling");
        snapshot.stop_requested = true;
        expect(autopilotRolePresentation(snapshot, "recon").state).toBe("stopping");
        snapshot.task.state = "cancelled";
        expect(autopilotRolePresentation(snapshot, "recon").state).toBe("stopping");
        snapshot.delegations[0]!.cleanup_pending = false;
        expect(autopilotRolePresentation(snapshot, "recon").state).toBe("stopped");
    });
    it("observes the owned HTTP run even after run_started child ready", () => {
        const snapshot = finishedRole();
        snapshot.steps[0]!.role = "fuzzer"; snapshot.plans[0]!.steps[0]!.role = "fuzzer";
        snapshot.resources = [{ id: "resource", action_id: "action", kind: "run", resource_id: "campaign", run_id: "run", status: "active" }];
        expect(autopilotRolePresentation(snapshot, "fuzzer")).toMatchObject({ state: "working", busy: true });
        snapshot.resources[0]!.status = "unknown";
        expect(autopilotRolePresentation(snapshot, "fuzzer").state).toBe("unknown");
        snapshot.stop_requested = true;
        expect(autopilotRolePresentation(snapshot, "fuzzer").state).toBe("stopping");
    });
    it("does not call a completed step ready without its accepted typed result", () => {
        const snapshot = finishedRole(); snapshot.delegations[0]!.result = undefined;
        expect(autopilotRolePresentation(snapshot, "recon").state).toBe("unknown");
    });
    it("keeps real child activity ahead of its waiting Planner collector", () => {
        expect(automaticAutopilotRole([{ role: "planner", state: "working", busy: true, resultOrderUnknown: false }, { role: "fuzzer", state: "working", busy: true, resultOrderUnknown: false }])).toBe("fuzzer");
    });
    it("does not hide a failed Planner update behind an earlier prepared plan", () => {
        const snapshot = autopilotFixture();
        snapshot.turns = [{ id: "failed-update", status: "failed", reply: "", started_at: "2026-10-29T00:00:00Z", finished_at: "2026-10-29T00:00:01Z", failure: { code: "MODEL_UNAVAILABLE", message: "Model unavailable", retryable: true } }];
        expect(autopilotRolePresentation(snapshot, "planner")).toMatchObject({ state: "failed", detail: "MODEL_UNAVAILABLE: Model unavailable" });
    });
});

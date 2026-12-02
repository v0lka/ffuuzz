import { defaultAutopilotLimits, type AutopilotCommandResult, type AutopilotObservation, type AutopilotSnapshot } from "@/types/autopilot";
export const autopilotTaskID = "11111111-1111-4111-8111-111111111111";
export const autopilotScopeID = "22222222-2222-4222-8222-222222222222";
export const autopilotReportID = "33333333-3333-4333-8333-333333333333";
export const autopilotAttemptID = "44444444-4444-4444-8444-444444444444";
export const autopilotQuestionID = "55555555-5555-4555-8555-555555555555";
export const autopilotRecordingID = "66666666-6666-4666-8666-666666666666";
export const autopilotTimestamp = "2026-10-26T10:00:00Z";
export function autopilotFixture(revision = 3): AutopilotSnapshot {
    return {
        task: { id: autopilotTaskID, goal: "Review the selected fixture traffic", goal_version: 1, backend_id: "default", state: "ready", revision, plan_version: 1, input_refs: [autopilotRecordingID], constraints_ref: autopilotScopeID, approved_constraints_ref: "", limits: { ...defaultAutopilotLimits }, usage: { target_attempts: 0, model_calls: 0, input_tokens: 0, output_tokens: 0, child_launches: 0, replans: 0 }, created_at: autopilotTimestamp, updated_at: autopilotTimestamp, started_at: "0001-01-01T00:00:00Z", deadline_at: "0001-01-01T00:00:00Z", report_ref: "" },
        budget_revision: 0, watermark: revision, stop_requested: false,
        plans: [{ version: 1, constraints_ref: autopilotScopeID, steps: [{ id: "77777777-7777-4777-8777-777777777777", role: "recon", objective: "Review immutable inputs", depends_on: [], required: true, status: "pending" }] }],
        steps: [{ id: "77777777-7777-4777-8777-777777777777", role: "recon", objective: "Review immutable inputs", depends_on: [], required: true, status: "pending" }],
        delegations: [], resources: [], messages: [], turns: [], events: [{ seq: revision, revision, kind: "plan_saved", entity_id: "1", at: autopilotTimestamp }], attempt_refs: [],
        scope: { targets: [{ origin: "https://fixture.invalid", allow_paths: ["/"], exclude_paths: [], methods: ["GET"] }], credentials: [], redirects: "none", allow_fuzzing: false, allow_reproduction: false },
    };
}
export function autopilotObservation(snapshot = autopilotFixture(), reset = false): AutopilotObservation { return { snapshot, watermark: snapshot.watermark, events: snapshot.events, reset }; }
export const autopilotReceipt = (kind = "start", revision = 4): AutopilotCommandResult => ({ accepted: true, journaled: true, receipt: { task_id: autopilotTaskID, kind, entity_id: autopilotTaskID, revision, seq: revision } });
export const autopilotReply = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

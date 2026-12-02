import type { AutopilotSnapshot } from "@/types/autopilot";
import { autopilotFixture, autopilotReceipt, autopilotTimestamp } from "./autopilot-fixtures";

export const executionInstanceID = "88888888-8888-4888-8888-888888888888";
export const executionStartRef = "99999999-9999-4999-8999-999999999999";
export function pausedAutopilotFixture(revision = 1): AutopilotSnapshot {
    const snapshot = autopilotFixture(4);
    return { ...snapshot, task: { ...snapshot.task, state: "running", started_at: autopilotTimestamp, approved_constraints_ref: snapshot.task.constraints_ref },
        execution: { instance_id: executionInstanceID, revision, state: "paused", phase: "orchestration", failure: { code: "ORCHESTRATION_INACTIVE", message: "Execution paused" }, recovery: { start_ref: executionStartRef } } };
}
export const resumeReceipt = () => autopilotReceipt("task_started");

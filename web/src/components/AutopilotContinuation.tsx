import { useState } from "react";
import { useAutopilotCommand } from "@/hooks/autopilot";
import {
    autopilotTerminal,
    type AutopilotContinueRequest,
    type AutopilotSnapshot,
    type AutopilotStep,
} from "@/types/autopilot";
import { AutopilotCommandStatus } from "./AutopilotControls";

const blockers: Record<string, string> = {
    WAITING_ANSWERS: "Answer this role’s questions before continuing.",
    WORK_PENDING: "Wait for owned work and cleanup to finish.",
    LIMIT: "The task has no capacity for another role attempt.",
    STOPPED: "This task is stopping or has finished.",
    INPUTS_UNAVAILABLE: "The saved inputs for continuing this role are unavailable.",
};

export function AutopilotContinueRole({
    snapshot,
    step,
    onShowStep,
}: {
    snapshot: AutopilotSnapshot;
    step: AutopilotStep;
    onShowStep: (id: string) => void;
}) {
    // The original step keeps the command identity even when its projection or
    // answers change. Unknown acceptance always retries the frozen request.
    const command = useAutopilotCommand("continue", snapshot.task.id, step.id);
    const option = step.continuation;
    const identity = JSON.stringify([option?.delegation_id, option?.answer_ids]);
    const [acknowledgement, setAcknowledgement] = useState({ identity: "", checked: false });
    const acknowledged = acknowledgement.identity === identity && acknowledgement.checked;
    const label = step.role.charAt(0).toUpperCase() + step.role.slice(1);
    const locked =
        snapshot.stop_requested ||
        autopilotTerminal(snapshot.task.state) ||
        command.pending ||
        command.unknown ||
        command.attempt?.phase === "accepted";
    const allowed = !!option?.ready && !locked && (!option.requires_effects_acknowledgement || acknowledged);
    const submit = () => {
        if (!option || !allowed) return;
        const body: AutopilotContinueRequest = {
            expected_revision: snapshot.task.revision,
            delegation_id: option.delegation_id,
            answer_ids: [...option.answer_ids],
            acknowledge_previous_effects: option.requires_effects_acknowledgement && acknowledged,
        };
        void command.submit(body).catch(() => {});
    };
    return (
        <section
            aria-label={`${label} continuation ${step.id}`}
            className="rounded-box border border-base-300 p-3 space-y-2"
        >
            <h4 className="text-sm font-semibold">{label} continuation</h4>
            {step.continued_by_step_id ? (
                <p className="text-xs">
                    The previous result remains in history.{" "}
                    <button type="button" className="link" onClick={() => onShowStep(step.continued_by_step_id!)}>
                        View continued step
                    </button>
                </p>
            ) : (
                option && (
                    <>
                        <p className="text-xs">
                            Continuing starts a new role attempt. Previous results stay in history.
                            {option.affected_steps > 0 ? ` Affected steps: ${option.affected_steps}.` : ""}
                        </p>
                        {!option.ready && (
                            <p role="status" className="text-xs opacity-70">
                                {blockers[option.blocker]}
                            </p>
                        )}
                        {option.requires_effects_acknowledgement && (
                            <label className="flex gap-2 items-start text-xs">
                                <input
                                    aria-label={`Acknowledge previous effects for ${label}`}
                                    type="checkbox"
                                    className="checkbox checkbox-sm"
                                    checked={acknowledged}
                                    disabled={locked || !option.ready}
                                    onChange={(event) =>
                                        setAcknowledgement({ identity, checked: event.target.checked })
                                    }
                                />
                                <span>
                                    I understand that continuing may repeat earlier HTTP checks or reproductions.
                                </span>
                            </label>
                        )}
                        <button type="button" className="btn btn-primary btn-sm" disabled={!allowed} onClick={submit}>
                            Continue {label}
                        </button>
                    </>
                )
            )}
            <AutopilotCommandStatus command={command} label="Role continuation" />
        </section>
    );
}

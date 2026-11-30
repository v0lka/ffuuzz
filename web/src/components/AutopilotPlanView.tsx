import { type AutopilotSnapshot } from "@/types/autopilot";
import { roleLabels } from "@/utils/autopilotRoles";
import { useState } from "react";
import { AutopilotContinueRole } from "./AutopilotContinuation";

export function AutopilotPlanView({ snapshot }: { snapshot: AutopilotSnapshot }) {
    const [version, setVersion] = useState<number | null>(null);
    const plan = snapshot.plans.find((row) => row.version === (version ?? snapshot.task.plan_version));
    const continuations = snapshot.steps.filter((step) => step.continuation || step.continued_by_step_id);
    const showStep = (id: string) => {
        const next = [...snapshot.plans].reverse().find((row) => row.steps.some((step) => step.id === id));
        if (next) setVersion(next.version);
    };
    return (
        <section aria-label="Task plan" className="min-w-0 rounded-box border border-base-300 p-4 space-y-3">
            <div className="flex flex-wrap gap-3 items-center">
                <h2 className="font-semibold text-lg">Plan</h2>
                <label className="text-sm">
                    Version
                    <select
                        aria-label="Plan version"
                        className="select select-bordered select-sm ml-2"
                        value={version ?? snapshot.task.plan_version}
                        onChange={(event) => setVersion(Number(event.target.value))}
                    >
                        {!snapshot.plans.length && <option value={0}>No plan yet</option>}
                        {snapshot.plans.map((row) => (
                            <option key={row.version} value={row.version}>
                                {row.version}
                                {row.version === snapshot.task.plan_version ? " (current)" : ""}
                            </option>
                        ))}
                    </select>
                </label>
            </div>
            {plan ? (
                <>
                    <p className="text-xs font-mono break-all">Scope version: {plan.constraints_ref}</p>
                    <ol className="space-y-3">
                        {plan.steps.map((step, index) => {
                            const current = snapshot.steps.find((row) => row.id === step.id) ?? step;
                            const result = snapshot.delegations.find((row) => row.step_id === step.id);
                            return (
                                <li
                                    id={`step-${step.id}`}
                                    key={step.id}
                                    className="rounded-box bg-base-200 p-3 space-y-1"
                                >
                                    <p className="text-sm font-semibold">
                                        {index + 1}. {roleLabels[step.role as keyof typeof roleLabels] ?? step.role} ·{" "}
                                        {step.required ? "Required" : "Optional"} · {current.status}
                                    </p>
                                    <p className="text-sm whitespace-pre-wrap break-words">{step.objective}</p>
                                    {step.depends_on.length > 0 && (
                                        <p className="text-xs opacity-70">After: {step.depends_on.join(", ")}</p>
                                    )}
                                    {result?.result && (
                                        <>
                                            <p className="text-sm whitespace-pre-wrap break-words">
                                                {result.result.summary}
                                            </p>
                                            {result.result.limitations.map((limitation, position) => (
                                                <p
                                                    key={position}
                                                    className="text-xs text-warning whitespace-pre-wrap break-words"
                                                >
                                                    {limitation}
                                                </p>
                                            ))}
                                        </>
                                    )}
                                    {result?.failure && (
                                        <p role="status" className="text-xs text-warning">
                                            Role failed: {result.failure.code}. Saved facts remain available.
                                        </p>
                                    )}
                                    {result?.cleanup_pending && (
                                        <p role="status" className="text-xs">
                                            Owned work is still being settled.
                                        </p>
                                    )}
                                </li>
                            );
                        })}
                    </ol>
                </>
            ) : (
                <p className="text-sm opacity-70">Save inputs and scope, then ask Planner to prepare a plan.</p>
            )}
            {continuations.length > 0 && (
                <section aria-label="Role continuations" className="space-y-3">
                    <h3 className="text-sm font-semibold">Continue answered roles</h3>
                    {continuations.map((step) => (
                        <AutopilotContinueRole key={step.id} snapshot={snapshot} step={step} onShowStep={showStep} />
                    ))}
                </section>
            )}
        </section>
    );
}

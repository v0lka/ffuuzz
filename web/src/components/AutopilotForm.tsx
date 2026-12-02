import { useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { listLLMBackends } from "@/api/llmBackends";
import { autopilotError } from "@/api/autopilot";
import {
    defaultAutopilotLimits,
    type AutopilotCreateRequest,
    type AutopilotLimits,
    type AutopilotPlanningMode,
} from "@/types/autopilot";
import { UnsavedChangesWarning } from "./UnsavedChangesWarning";

export { AutopilotScopeForm } from "./AutopilotScopeForm";

const limitFields: { key: keyof AutopilotLimits; label: string; min: number; max: number }[] = [
    { key: "duration_seconds", label: "Task duration (seconds)", min: 1, max: 86400 },
    { key: "target_attempts", label: "HTTP request budget", min: 1, max: 1000000 },
    { key: "rate", label: "Requests per second", min: 1, max: 1000 },
    { key: "concurrency", label: "Concurrent requests", min: 1, max: 64 },
    { key: "model_calls", label: "Model call budget", min: 1, max: 1000 },
    { key: "tokens", label: "Token budget", min: 1, max: 10000000 },
    { key: "child_launches", label: "Role launch budget", min: 1, max: 12 },
    { key: "replans", label: "Replan budget", min: 0, max: 3 },
];
export function AutopilotCreateForm({
    locked,
    onSubmit,
}: {
    locked: boolean;
    onSubmit: (body: AutopilotCreateRequest) => void | Promise<unknown>;
}) {
    const [goal, setGoal] = useState(""),
        [backend, setBackend] = useState("default");
    const [planningMode, setPlanningMode] = useState<AutopilotPlanningMode>("");
    const [limits, setLimits] = useState<AutopilotLimits>({ ...defaultAutopilotLimits });
    const submitted = useRef(false);
    const dirty =
        goal !== "" ||
        backend !== "default" ||
        planningMode !== "" ||
        limitFields.some(({ key }) => limits[key] !== defaultAutopilotLimits[key]);
    const profiles = useQuery({
        queryKey: ["llm", "backends"],
        queryFn: ({ signal }) => listLLMBackends(signal),
        retry: false,
        staleTime: 60000,
    });
    const choices = profiles.data?.filter((profile) => profile.provider === "openai");
    return (
        <>
            <UnsavedChangesWarning when={() => dirty && !locked && !submitted.current} />
            <form
                onSubmit={(event) => {
                    event.preventDefault();
                    if (locked || submitted.current) return;
                    submitted.current = true;
                    void Promise.resolve(
                        onSubmit({
                            goal: goal.trim(),
                            backend_id: backend,
                            limits,
                            ...(planningMode ? { planning_mode: planningMode } : {}),
                        }),
                    ).catch(() => {
                        submitted.current = false;
                    });
                }}
                className="ff-flat-form space-y-4"
            >
                <fieldset disabled={locked} className="ff-row-fields space-y-4">
                    <label className="form-control block text-sm">
                        Task goal
                        <textarea
                            aria-label="Task goal"
                            className="textarea textarea-bordered mt-1 w-full"
                            required
                            rows={3}
                            maxLength={4096}
                            value={goal}
                            onChange={(event) => setGoal(event.target.value)}
                        />
                    </label>
                    <label className="block text-sm">
                        Planning mode
                        <select
                            aria-label="Planning mode"
                            aria-describedby="autopilot-planning-mode-help"
                            className="select select-bordered mt-1 w-full"
                            value={planningMode}
                            onChange={(event) => setPlanningMode(event.target.value as AutopilotPlanningMode)}
                        >
                            <option value="">Unrestricted plan</option>
                            <option value="saved_analysis">Saved-data analysis</option>
                        </select>
                    </label>
                    <p id="autopilot-planning-mode-help" className="text-xs opacity-70">
                        Saved-data analysis plans Recon and Reporter over selected saved recordings. Planning mode is
                        fixed at creation and does not grant HTTP permissions.
                    </p>
                    <label className="block text-sm">
                        Model profile
                        <select
                            aria-label="Model profile"
                            className="select select-bordered mt-1 w-full"
                            value={backend}
                            onChange={(event) => setBackend(event.target.value)}
                        >
                            {!choices?.some((profile) => profile.id === backend) && (
                                <option value={backend}>{backend} — metadata unavailable</option>
                            )}
                            {choices?.map((profile) => (
                                <option key={profile.id} value={profile.id} disabled={!profile.enabled}>
                                    {profile.id} · {profile.model || "model not configured"}
                                    {profile.enabled ? "" : " (disabled)"}
                                </option>
                            ))}
                        </select>
                    </label>
                    {profiles.error && (
                        <p role="alert">
                            {autopilotError(profiles.error).message}{" "}
                            <button
                                className="link"
                                type="button"
                                onClick={() => {
                                    void profiles.refetch();
                                }}
                            >
                                Reload model profiles
                            </button>
                        </p>
                    )}
                    <p className="text-xs opacity-75">
                        {profiles.isSuccess && !choices?.some((profile) => profile.enabled)
                            ? "Enable a model to prepare a plan. You can save a draft first."
                            : "One model profile can serve Planner and all four roles."}{" "}
                        <Link className="link link-primary" to="/config#settings-models">
                            Set up AI connection
                        </Link>
                    </p>
                    <div className="grid sm:grid-cols-2 lg:grid-cols-4 gap-3">
                        {limitFields.map((field) => (
                            <label key={field.key} className="text-xs">
                                {field.label}
                                <input
                                    aria-label={field.label}
                                    className="input input-bordered input-sm mt-1 w-full"
                                    type="number"
                                    required
                                    min={field.min}
                                    max={field.max}
                                    step={1}
                                    value={limits[field.key]}
                                    onChange={(event) =>
                                        setLimits((previous) => ({
                                            ...previous,
                                            [field.key]: Number(event.target.value),
                                        }))
                                    }
                                />
                            </label>
                        ))}
                    </div>
                    <button className="btn btn-primary" disabled={!goal.trim()} type="submit">
                        Create task
                    </button>
                </fieldset>
            </form>
        </>
    );
}

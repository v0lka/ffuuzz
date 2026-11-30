import { type AutopilotSnapshot } from "@/types/autopilot";
import { Link } from "react-router-dom";
export { AutopilotRoleCards } from "./AutopilotRoles";
export function AutopilotBudgets({ snapshot }: { snapshot: AutopilotSnapshot }) {
    const { limits, usage } = snapshot.task;
    const rows = [
        ["HTTP requests", usage.target_attempts, limits.target_attempts],
        ["Model calls", usage.model_calls, limits.model_calls],
        ["Tokens", usage.input_tokens + usage.output_tokens, limits.tokens],
        ["Role launches", usage.child_launches, limits.child_launches],
        ["Replans", usage.replans, limits.replans],
    ];
    return (
        <section aria-label="Shared task budgets" className="min-w-0 rounded-box border border-base-300 p-4 space-y-3">
            <h2 className="font-semibold">Shared task budgets</h2>
            <dl className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-5 gap-3">
                {rows.map(([label, used, limit]) => (
                    <div key={label}>
                        <dt className="text-xs opacity-70">{label}</dt>
                        <dd className="font-mono text-sm">
                            {used} / {limit}
                        </dd>
                    </div>
                ))}
            </dl>
            <p className="text-xs opacity-70">
                {limits.duration_seconds}s task duration · {limits.rate} requests/s · {limits.concurrency} concurrent
                requests. Budgets are shared across roles and plans.
            </p>
        </section>
    );
}
export function AutopilotJournal({ snapshot }: { snapshot: AutopilotSnapshot }) {
    return (
        <section aria-label="Task journal" className="min-w-0 rounded-box border border-base-300 p-4 space-y-3">
            <h2 className="font-semibold">Journal and owned work</h2>
            <ul className="space-y-2 text-xs">
                {snapshot.resources.map((resource) => (
                    <li key={resource.id} className="break-all">
                        {resource.kind === "run" && resource.run_id ? (
                            <Link
                                className="link"
                                to={`/campaigns/${encodeURIComponent(resource.resource_id)}?campaign_run=${encodeURIComponent(resource.run_id)}`}
                            >
                                HTTP run {resource.run_id}
                            </Link>
                        ) : resource.kind === "reproduction" ? (
                            <Link className="link" to={`?attempt=${encodeURIComponent(resource.resource_id)}`}>
                                Reproduction {resource.resource_id}
                            </Link>
                        ) : (
                            <span>
                                {resource.kind} {resource.resource_id}
                            </span>
                        )}{" "}
                        · {resource.status}
                    </li>
                ))}
            </ul>
            <ol className="max-h-56 overflow-auto text-xs space-y-2">
                {snapshot.events.slice(-128).map((event) => (
                    <li key={event.seq} className="flex flex-wrap gap-2">
                        <span className="font-mono">#{event.seq}</span>
                        <time dateTime={event.at}>{new Date(event.at).toLocaleTimeString()}</time>
                        <span>{event.kind}</span>
                        <span className="font-mono break-all opacity-60">{event.entity_id}</span>
                    </li>
                ))}
            </ol>
            <p className="text-xs opacity-60">
                Showing the retained journal, up to 128 events. The current snapshot includes results beyond this
                window.
            </p>
        </section>
    );
}

export { AutopilotPlanView } from "./AutopilotPlanView";

export { AutopilotChat } from "./AutopilotChat";

export { AutopilotAttemptView, AutopilotReportView } from "./AutopilotResults";

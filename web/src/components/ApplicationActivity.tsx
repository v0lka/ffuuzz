import { useEffect, useRef } from "react";
import { Link } from "react-router-dom";
import { ChevronDown, Sparkles } from "lucide-react";
import { useHealth } from "@/hooks/queries";
import { useTrafficActivity } from "@/hooks/trafficActivity";
import { useObservedActivities, type ObservedActivity } from "@/hooks/observedActivity";
import { trafficActivityLabel } from "./TrafficActivity";
import { StatusSignal, type WorkPhase } from "./WorkProgress";
import { TimeAgo } from "./TimeAgo";

function priority(item: ObservedActivity) {
    if (item.phase === "error" || item.phase === "unknown" || item.attention) return 0;
    return item.phase === "waiting" ? 2 : 1;
}

export function ApplicationActivity() {
    const health = useHealth();
    const traffic = useTrafficActivity();
    const observations = useObservedActivities();
    const popup = useRef<HTMLDetailsElement>(null);
    useEffect(() => {
        const close = (event: PointerEvent | KeyboardEvent) => {
            if (
                event instanceof KeyboardEvent ? event.key === "Escape" : !popup.current?.contains(event.target as Node)
            ) {
                if (popup.current) popup.current.open = false;
            }
        };
        document.addEventListener("pointerdown", close);
        document.addEventListener("keydown", close);
        return () => {
            document.removeEventListener("pointerdown", close);
            document.removeEventListener("keydown", close);
        };
    }, []);

    const items: ObservedActivity[] = [
        ...Array.from(observations?.values() ?? []),
        ...(traffic.data ?? []).map(
            (item): ObservedActivity => ({
                label: trafficActivityLabel(item),
                phase: traffic.isError
                    ? "unknown"
                    : item.phase === "attention"
                      ? "error"
                      : item.phase === "starting" || item.phase === "saving"
                        ? "transition"
                        : "active",
                href:
                    item.kind === "browser"
                        ? `/recordings?browser_session=${encodeURIComponent(item.id)}&capture=browser`
                        : item.phase === "starting"
                          ? "/crawl"
                          : `/crawl?id=${encodeURIComponent(item.id)}`,
                detail: traffic.isError ? "Last saved collection state; current activity is not confirmed." : undefined,
            }),
        ),
    ].sort((a, b) => priority(a) - priority(b));
    const connection = health.isLoading
        ? "Checking connection…"
        : health.isError
          ? "Connection check failed"
          : !health.data
            ? "Connection not confirmed"
            : health.data.status === "ok"
              ? "Available"
              : "Server needs attention";
    const problem =
        health.isError || (health.data && health.data.status !== "ok") || (!health.data && !health.isLoading)
            ? connection
            : traffic.isError || (!traffic.data && !traffic.isLoading)
              ? "Activity updates unavailable"
              : undefined;
    const primary = items[0];
    const loading = health.isLoading || traffic.isLoading;
    const label = problem ?? (loading ? "Checking observed activity…" : (primary?.label ?? "No activity observed"));
    const phase: WorkPhase = problem
        ? !health.isError && health.data && health.data.status !== "ok"
            ? "error"
            : "unknown"
        : loading
          ? "transition"
          : (primary?.phase ?? "waiting");
    const activeAutopilot = primary?.kind === "autopilot" && phase === "active" && !problem && !loading;
    const attention = !!problem || !!primary?.attention || phase === "error" || phase === "unknown";
    return (
        <details ref={popup} className="ff-application-activity">
            <summary
                className="ff-application-summary"
                data-attention={attention}
                aria-label={`Application status: ${label}`}
            >
                {primary?.kind === "autopilot" && !attention && !loading ? (
                    <Sparkles
                        className={`ff-activity-sparkle${activeAutopilot ? " is-working" : ""}`}
                        size={15}
                        aria-hidden="true"
                    />
                ) : (
                    <StatusSignal phase={primary?.attention && phase === "waiting" ? "error" : phase} />
                )}
                <span className="ff-application-label">{label}</span>
                {!problem && !loading && items.length > 1 && (
                    <span className="ff-application-count">+{items.length - 1}</span>
                )}
                <ChevronDown size={13} aria-hidden="true" />
            </summary>
            <section className="ff-application-popover" aria-label="Observed activity">
                <h2 className="font-semibold text-sm">Observed activity</h2>
                {problem && (
                    <p role="status" className="text-warning text-sm">
                        {problem}. Accepted work may still be running.
                    </p>
                )}
                {items.length ? (
                    <ul>
                        {items.map((item, index) => (
                            <li key={`${item.href}:${item.label}:${index}`}>
                                <StatusSignal phase={problem ? "unknown" : item.phase} />
                                <div className="min-w-0">
                                    {item.href ? (
                                        <Link
                                            to={item.href}
                                            className="link"
                                            onClick={() => {
                                                if (popup.current) popup.current.open = false;
                                            }}
                                        >
                                            {item.label}
                                        </Link>
                                    ) : (
                                        <span>{item.label}</span>
                                    )}
                                    {item.detail && <p className="text-xs opacity-75 break-words">{item.detail}</p>}
                                    {item.updatedAt && (
                                        <p className="text-xs opacity-70">
                                            State saved <TimeAgo date={item.updatedAt} />
                                        </p>
                                    )}
                                </div>
                            </li>
                        ))}
                    </ul>
                ) : (
                    <p className="text-sm">
                        {loading
                            ? "Reading available activity…"
                            : "No activity is reported by the observed workspaces."}
                    </p>
                )}
                <div className="ff-application-connection">
                    <p>Server connection: {connection}</p>
                    {health.dataUpdatedAt > 0 && (
                        <p>
                            Last successful check <TimeAgo date={new Date(health.dataUpdatedAt).toISOString()} />
                        </p>
                    )}
                </div>
                <p className="text-xs opacity-75">
                    This is not a complete background task list. Other work may still be running.
                </p>
            </section>
        </details>
    );
}

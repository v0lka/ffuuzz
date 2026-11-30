import { useEffect, useState } from "react";
import { Clock3, CircleCheck, CircleHelp, CircleAlert } from "lucide-react";
import { TimeAgo } from "./TimeAgo";
import { useObservedActivity } from "@/hooks/observedActivity";

export type WorkPhase = "active" | "transition" | "queued" | "waiting" | "finished" | "error" | "unknown";

export function StatusSignal({ phase }: { phase: WorkPhase }) {
    const Icon =
        phase === "finished"
            ? CircleCheck
            : phase === "error"
              ? CircleAlert
              : phase === "unknown"
                ? CircleHelp
                : phase === "queued" || phase === "waiting"
                  ? Clock3
                  : undefined;
    return Icon ? (
        <Icon size={16} aria-hidden="true" />
    ) : (
        <span aria-hidden="true" className={phase === "transition" ? "ff-status-spinner" : "ff-status-dot"} />
    );
}
interface Props {
    label: string;
    phase: WorkPhase;
    since?: string;
    until?: string;
    asOf?: string;
    timingLabel?: string;
    completed?: number;
    total?: number;
    countLabel?: string;
    updatedAt?: string;
    observe?: boolean;
}

function timestamp(value?: string): number | undefined {
    const time = value ? Date.parse(value) : Number.NaN;
    return Number.isFinite(time) && time >= 0 ? time : undefined;
}

export function formatElapsed(milliseconds: number): string {
    const seconds = Math.floor(milliseconds / 1000);
    const hours = Math.floor(seconds / 3600),
        minutes = Math.floor((seconds % 3600) / 60);
    return hours ? `${hours}h ${minutes}m ${seconds % 60}s` : minutes ? `${minutes}m ${seconds % 60}s` : `${seconds}s`;
}

// Timers observe server timestamps. Limits and budgets never become progress totals.
export function WorkProgress({
    label,
    phase,
    since,
    until,
    asOf,
    timingLabel = "Elapsed",
    completed,
    total,
    countLabel = "Items processed",
    updatedAt,
    observe = true,
}: Props) {
    const frozenActivity = !!asOf && ["active", "transition", "queued"].includes(phase);
    useObservedActivity(
        observe
            ? {
                  label: frozenActivity ? `Saved: ${label}` : label,
                  phase: frozenActivity ? "unknown" : phase,
                  updatedAt: updatedAt ?? asOf,
              }
            : null,
    );
    const [now, setNow] = useState(() => Date.now());
    const start = timestamp(since),
        end = timestamp(until),
        saved = timestamp(asOf);
    const ticking =
        (phase === "active" || phase === "transition" || phase === "queued") &&
        start !== undefined &&
        start <= now &&
        end === undefined &&
        saved === undefined;
    useEffect(() => {
        setNow(Date.now());
        if (!ticking) return;
        const timer = setInterval(() => setNow(Date.now()), 1000);
        return () => clearInterval(timer);
    }, [ticking, since, until, asOf]);
    const bound = end ?? saved ?? (ticking ? now : undefined);
    const duration =
        start !== undefined && bound !== undefined && bound >= start && bound <= now ? bound - start : undefined;
    const counted =
        completed !== undefined &&
        total !== undefined &&
        Number.isSafeInteger(completed) &&
        Number.isSafeInteger(total) &&
        total > 0 &&
        completed >= 0 &&
        completed <= total;
    return (
        <div className="ff-work-progress" aria-label={label}>
            <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
                <span className="inline-flex items-center gap-2 font-medium" aria-live="polite">
                    <StatusSignal phase={phase} />
                    {label}
                </span>
                {duration !== undefined && (
                    <span className="ff-elapsed" aria-live="off">
                        {saved !== undefined && end === undefined ? "Elapsed at saved update" : timingLabel}:{" "}
                        <time dateTime={`PT${Math.floor(duration / 1000)}S`}>{formatElapsed(duration)}</time>
                    </span>
                )}
            </div>
            {timestamp(updatedAt) !== undefined && (
                <p className="ff-state-updated">
                    State saved <TimeAgo date={updatedAt!} />
                </p>
            )}
            {counted && (
                <div className="space-y-1.5">
                    <p className="text-sm">
                        {countLabel}: {completed.toLocaleString()} / {total.toLocaleString()}{" "}
                        <span className="opacity-70">({Math.floor((completed / total) * 100)}%)</span>
                    </p>
                    <progress
                        className="progress progress-primary w-full"
                        aria-label={countLabel}
                        value={completed}
                        max={total}
                    />
                </div>
            )}
        </div>
    );
}

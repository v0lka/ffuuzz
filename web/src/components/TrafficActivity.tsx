import { Link } from "react-router-dom";
import type { TrafficActivity } from "@/hooks/trafficActivity";
import { StatusSignal } from "./WorkProgress";

export function trafficActivityLabel({ kind, phase }: TrafficActivity) {
    if (phase === "attention") return "Browser capture needs attention";
    if (phase === "saving") return kind === "browser" ? "Saving browser capture" : "Saving crawl results";
    if (phase === "stopping") return kind === "browser" ? "Stopping recording" : "Stopping crawl";
    if (phase === "starting") return kind === "browser" ? "Opening test browser" : "Starting crawler";
    return kind === "browser" ? "Browser recording" : "Crawler running";
}

export function TrafficActivityLinks({
    data,
    stale,
    browserSession,
}: {
    data?: TrafficActivity[];
    stale: boolean;
    browserSession?: string;
}) {
    const items = data?.filter((item) => item.kind !== "browser" || item.id !== browserSession);
    if (!items?.length) return null;
    if (stale)
        return (
            <p role="status" className="text-sm text-warning">
                Traffic activity could not be refreshed.
            </p>
        );
    return (
        <ul aria-label="Active traffic collection" className="ff-traffic-activity">
            {items.map((item) => (
                <li key={item.id}>
                    <Link
                        to={
                            item.kind === "browser"
                                ? `/recordings?browser_session=${item.id}&capture=browser`
                                : item.phase === "starting"
                                  ? "/crawl"
                                  : `/crawl?id=${item.id}`
                        }
                    >
                        <StatusSignal
                            phase={
                                item.phase === "attention"
                                    ? "error"
                                    : item.phase === "saving" || item.phase === "starting"
                                      ? "transition"
                                      : "active"
                            }
                        />
                        {trafficActivityLabel(item)}
                    </Link>
                </li>
            ))}
        </ul>
    );
}

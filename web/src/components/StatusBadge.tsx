import type { CampaignStatus, FindingType, FindingStatus } from "@/types/api";

const campaignStatusColors: Record<CampaignStatus, string> = {
    CREATED: "badge-neutral",
    STARTING: "badge-info",
    RUNNING: "badge-success",
    STOPPING: "badge-warning",
    STOPPED: "badge-ghost",
    FINISHED: "badge-primary",
    FAILED: "badge-error",
};

export const findingTypeColors: Record<FindingType, string> = {
    TIMEOUT: "badge-warning",
    SERVER_ERROR: "badge-error",
    LATENCY_REGRESSION: "badge-info",
    REGEX_MATCH: "badge-secondary",
    STATUS_CODE_CHANGE: "badge-warning",
    RESPONSE_SIZE_CHANGE: "badge-info",
    HEADER_CHANGE: "badge-info",
    RESPONSE_DIFF: "badge-secondary",
    CONNECTION_ERROR: "badge-warning",
    OPEN_REDIRECT: "badge-error",
    REFLECTION: "badge-warning",
    ISOLATION_FOREST_ANOMALY: "badge-info",
    EMBEDDING_ANOMALY: "badge-info",
};

const findingStatusColors: Record<FindingStatus, string> = {
    UNCONFIRMED: "badge-ghost",
    CONFIRMED: "badge-success",
};

export function CampaignStatusBadge({ status }: { status: CampaignStatus }) {
    return <span className={`badge badge-sm ${campaignStatusColors[status]}`}>{status}</span>;
}

export function FindingTypeBadge({ type, httpStatus }: { type: FindingType; httpStatus?: number }) {
    const label = type === "SERVER_ERROR" && httpStatus != null ? String(httpStatus) : type.replace(/_/g, " ");
    return <span className={`badge badge-sm ${findingTypeColors[type]}`}>{label}</span>;
}

export function FindingStatusBadge({ status }: { status: FindingStatus }) {
    return (
        <span
            title={
                status === "CONFIRMED"
                    ? "Detector observation reproduced; separate from a human vulnerability assessment"
                    : "Detector observation not confirmed"
            }
            className={`badge badge-sm ${findingStatusColors[status]}`}
        >
            {status}
        </span>
    );
}

const methodColors: Record<string, string> = {
    GET: "badge-info",
    POST: "badge-success",
    PUT: "badge-warning",
    PATCH: "badge-warning",
    DELETE: "badge-error",
};

export function MethodBadge({ method }: { method: string }) {
    return <span className={`badge badge-sm ${methodColors[method] ?? "badge-ghost"}`}>{method}</span>;
}

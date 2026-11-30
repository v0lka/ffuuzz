import { Link } from "react-router-dom";
import { ActionError } from "@/components/ActionError";
import { grpcOperationActive, type GRPCOperation, type GRPCStats } from "@/types/grpc";
import { grpcShape, grpcStatus } from "@/utils/grpc";
import type { useGRPCAction } from "@/hooks/grpc";

// Counters describe transport events, not successful application processing.
export function GRPCStatGrid({ stats }: { stats: GRPCStats }) {
    return (
        <dl className="grid grid-cols-2 sm:grid-cols-3 gap-3 text-sm">
            {(
                [
                    "attempts",
                    "headers_sent",
                    "messages_sent",
                    "headers_received",
                    "messages_received",
                    "retries_rejected",
                ] as const
            ).map((key) => (
                <div key={key}>
                    <dt className="capitalize opacity-70">{key.replace(/_/g, " ")}</dt>
                    <dd className="tabular-nums">{stats[key] ?? 0}</dd>
                </div>
            ))}
        </dl>
    );
}
export function GRPCState({ status }: { status: string }) {
    return (
        <span
            className={`badge badge-sm ${status === "RUNNING" || status === "QUEUED" ? "badge-info" : status === "FAILED" || status === "INTERRUPTED" ? "badge-error" : "badge-ghost"}`}
        >
            {status}
        </span>
    );
}

// Operation receipts expose only protocol summaries and known resource links.
export function GRPCOperationCard({
    operation,
    error,
    fetching,
    refresh,
}: {
    operation?: GRPCOperation;
    error?: Error | null;
    fetching: boolean;
    refresh: () => unknown;
}) {
    if (!operation)
        return error ? (
            <>
                <ActionError error={error} action="Could not load operation" />
                <button
                    type="button"
                    className="btn btn-sm"
                    disabled={fetching}
                    onClick={() => {
                        void refresh();
                    }}
                >
                    Refresh operation
                </button>
            </>
        ) : null;
    const result = operation.result;
    const stopControl = result && "requested" in result ? result : undefined;
    const resource =
        operation.kind === "discover_grpc"
            ? "schemas"
            : operation.kind.includes("campaign")
              ? "campaigns"
              : operation.kind === "reproduce_grpc_finding"
                ? "findings"
                : undefined;
    return (
        <section aria-label="gRPC operation" className="border border-base-300 rounded-box p-4 space-y-3 min-w-0">
            <div className="flex gap-2 items-center justify-between flex-wrap">
                <h3 className="font-semibold">Operation</h3>
                <GRPCState status={operation.status} />
            </div>
            <p className="font-mono text-xs break-all">
                <Link className="link" to={`/grpc/operations/${operation.id}`}>
                    {operation.id}
                </Link>
            </p>
            <p className="text-xs">{operation.kind.replace(/_/g, " ")}</p>
            <p role="status" className="text-sm">
                {stopControl
                    ? "Stop control received. This receipt does not confirm that the campaign has stopped. Refresh the campaign for its current status."
                    : grpcOperationActive(operation.status)
                      ? "Accepted; polling operation status. Do not resubmit the RPC."
                      : operation.status === "COMPLETED"
                        ? "Operation completed. This receipt does not prove application success or exploitability."
                        : `Operation ended: ${operation.error_code || operation.status}.`}
            </p>
            {operation.resource_id && resource && (
                <Link className="btn btn-sm btn-outline max-w-full" to={`/grpc/${resource}/${operation.resource_id}`}>
                    Open {resource === "schemas" ? "schema" : resource === "campaigns" ? "campaign" : "finding"}
                </Link>
            )}
            {result && "status_code" in result && (
                <div className="space-y-3">
                    <p className="text-sm">
                        RPC status: <strong>{grpcStatus(result.status_code)}</strong> · {grpcShape(result)}
                    </p>
                    <dl className="grid grid-cols-2 sm:grid-cols-3 gap-2 text-sm">
                        {[
                            ["Duration (ms)", result.duration_ms],
                            ["Queue wait (ms)", result.queue_wait_ms],
                            ["Request messages", result.request_messages],
                            ["Response messages", result.response_messages],
                            ["Request bytes", result.request_bytes],
                            ["Response bytes", result.response_bytes],
                        ].map(([label, value]) => (
                            <div key={label}>
                                <dt className="opacity-70">{label}</dt>
                                <dd>{value}</dd>
                            </div>
                        ))}
                    </dl>
                    <GRPCStatGrid stats={result.stats} />
                    {(result.response_limit || result.response_decode_error || result.failure_code) && (
                        <p role="status" className="text-warning text-sm">
                            {result.response_limit && "Response limit reached. "}
                            {result.response_decode_error && "Response protobuf could not be decoded. "}
                            {result.failure_code}
                        </p>
                    )}
                    {result.recording_id && (
                        <Link className="link link-primary" to={`/grpc/recordings/${result.recording_id}`}>
                            Open recorded RPC
                        </Link>
                    )}
                </div>
            )}
            {result && "method_count" in result && (
                <p className="text-sm">Discovered methods: {result.method_count}.</p>
            )}
            {result && "reproduced" in result && (
                <p role="status" className="text-sm">
                    Protocol anomaly reproduction: {result.reproduced ? "matched" : "did not match"}.
                </p>
            )}
            <ActionError error={error} action="Could not refresh operation; polling paused" />
            <button
                type="button"
                className="btn btn-sm"
                disabled={fetching}
                onClick={() => {
                    void refresh();
                }}
            >
                Refresh operation
            </button>
        </section>
    );
}
export function GRPCActionFeedback({ action }: { action: ReturnType<typeof useGRPCAction> }) {
    return (
        <div className="space-y-3">
            <ActionError error={action.error} action="gRPC action failed" />
            {action.unknown && (
                <p className="text-xs opacity-70">
                    {action.mode === "stop"
                        ? "Retrying Stop targets the same campaign run. Once accepted, follow the receipt and campaign status."
                        : action.scoped
                          ? "Retrying unchanged input reuses the same request key. Re-enter any original options before retrying, or explicitly prepare another action."
                          : "Retrying unchanged input reuses the same request key. Editing the input creates a new action. Accepted actions are followed by operation ID."}
                </p>
            )}
            <GRPCOperationCard
                operation={action.operation}
                error={action.operationError}
                fetching={action.fetching}
                refresh={action.refresh}
            />
            {((action.operation && !grpcOperationActive(action.operation.status)) ||
                (action.unknown && action.scoped && action.mode === "keyed")) && (
                <button type="button" className="btn btn-sm" onClick={action.reset}>
                    Prepare another action
                </button>
            )}
        </div>
    );
}

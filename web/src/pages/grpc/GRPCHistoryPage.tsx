import { useEffect, useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { useGRPCList } from "@/hooks/grpc";
import { useGRPCHistoryState } from "@/hooks/grpcHistoryState";
import { ActionError } from "@/components/ActionError";
import { Pagination } from "@/components/Pagination";
import { GRPCState } from "@/components/grpc/GRPCShared";
import type { GRPCCampaign, GRPCFinding, GRPCKind, GRPCObjectMap, GRPCRecording } from "@/types/grpc";
import { grpcIDPattern, grpcShape, grpcStatus, validateGRPCID } from "@/utils/grpc";
import { runCompletionLabel } from "@/utils/runCompletion";

// List cells are allowlisted summaries; payload and metadata values never render here.
function SummaryCells({ kind, item }: { kind: GRPCKind; item: GRPCObjectMap[GRPCKind] }) {
    if (kind === "recording") {
        const row = item as GRPCRecording;
        return (
            <>
                <td>{row.streaming_shape_known ? grpcShape(row) : "Stream shape unknown"}</td>
                <td>
                    {grpcStatus(row.status_code)}
                    {row.incomplete && <span className="badge badge-warning badge-sm ml-2">Incomplete</span>}
                </td>
                <td>
                    {row.request_messages} / {row.response_messages}
                </td>
            </>
        );
    }
    if (kind === "campaign") {
        const row = item as GRPCCampaign;
        return (
            <>
                <td>
                    <GRPCState status={row.status} />
                    {row.completion_reason && (
                        <p className="text-xs mt-1">{runCompletionLabel(row.completion_reason)}</p>
                    )}
                </td>
                <td>
                    {row.tests} tests · {row.calls_issued}/{row.max_rpcs} RPCs
                    {!row.run && <p className="text-xs opacity-70 mt-1">Run parameters unavailable</p>}
                </td>
                <td>{row.findings} findings</td>
            </>
        );
    }
    const row = item as GRPCFinding;
    return (
        <>
            <td>{row.criterion.kind}</td>
            <td>{row.confirmed ? "Confirmed protocol anomaly" : "Unconfirmed anomaly"}</td>
            <td>
                {row.reproduced === null || row.reproduced === undefined
                    ? "Not reproduced yet"
                    : row.reproduced
                      ? "Reproduction matched"
                      : "Reproduction did not match"}
            </td>
        </>
    );
}
export function GRPCHistoryPage({ kind }: { kind: GRPCKind }) {
    const { offset, campaignID, setOffset, setCampaignID, returnState } = useGRPCHistoryState(kind);
    const [filter, setFilter] = useState(campaignID),
        [lookup, setLookup] = useState("");
    const [error, setError] = useState<Error | null>(null);
    const navigate = useNavigate();
    const history = useGRPCList(kind, offset, campaignID);
    const rows = history.data?.items ?? [];
    useEffect(() => {
        setFilter(campaignID);
    }, [kind, campaignID]);
    const label = `${kind[0]!.toUpperCase()}${kind.slice(1)}s`;
    return (
        <div className="space-y-6 min-w-0">
            <header className="ff-page-header">
                <div className="min-w-0">
                    <p className="ff-page-eyebrow">
                        {kind === "recording"
                            ? "01 / INPUT · GRPC"
                            : kind === "campaign"
                              ? "02 / TEST · GRPC"
                              : "03 / DISCOVER · GRPC"}
                    </p>
                    <h1 className="text-2xl font-bold">gRPC {label}</h1>
                    <p className="ff-page-intro">
                        {kind === "recording"
                            ? "Saved native RPC traffic. Open a recording to inspect messages or prepare a replay."
                            : kind === "campaign"
                              ? "Native RPC campaigns, execution budgets and protocol findings."
                              : "Protocol anomalies, confirmation results and saved reproduction outcomes."}
                    </p>
                </div>
                <div className="ff-page-actions">
                    {kind === "campaign" && (
                        <Link className="btn btn-primary btn-sm" to="/grpc/campaigns/new">
                            New gRPC campaign
                        </Link>
                    )}
                    {kind === "recording" && (
                        <Link className="btn btn-primary btn-sm" to="/grpc/replay">
                            Configure replay
                        </Link>
                    )}
                    <button
                        type="button"
                        className="btn btn-sm"
                        disabled={history.isFetching}
                        onClick={() => {
                            void history.refetch();
                        }}
                    >
                        Refresh gRPC {kind}s
                    </button>
                </div>
            </header>
            <section aria-label="gRPC history controls" className="ff-overview-panel space-y-4">
                <p className="text-sm opacity-70">
                    Native gRPC history is separate from HTTP. Lists show safe summaries only; open a card to inspect
                    message structure and request private values explicitly.
                </p>
                <form
                    className="flex gap-2 flex-wrap items-end"
                    onSubmit={(event) => {
                        event.preventDefault();
                        try {
                            validateGRPCID(lookup);
                            setError(null);
                            navigate(`/grpc/${kind}s/${lookup}`, { state: returnState });
                        } catch (cause) {
                            setError(cause as Error);
                        }
                    }}
                >
                    <label className="grow min-w-0 text-sm">
                        Open {kind} ID
                        <input
                            aria-label={`Open gRPC ${kind} ID`}
                            required
                            pattern={grpcIDPattern}
                            className="input input-sm w-full"
                            value={lookup}
                            onChange={(event) => setLookup(event.target.value)}
                        />
                    </label>
                    <button type="submit" className="btn btn-sm">
                        Open {kind}
                    </button>
                </form>
                {kind === "finding" && (
                    <form
                        className="flex gap-2 flex-wrap items-end"
                        onSubmit={(event) => {
                            event.preventDefault();
                            try {
                                if (filter) validateGRPCID(filter, "Campaign filter");
                                setError(null);
                                setCampaignID(filter);
                            } catch (cause) {
                                setError(cause as Error);
                            }
                        }}
                    >
                        <label className="grow min-w-0 text-sm">
                            Campaign filter (optional UUID)
                            <input
                                aria-label="Filter gRPC findings by campaign"
                                pattern={grpcIDPattern}
                                className="input input-sm w-full"
                                value={filter}
                                onChange={(event) => setFilter(event.target.value)}
                            />
                        </label>
                        <button className="btn btn-sm" type="submit">
                            Apply campaign filter
                        </button>
                    </form>
                )}
                <ActionError error={error} action="Check gRPC history settings" />
            </section>
            <ActionError error={history.error} action={`Could not load gRPC ${kind}s`} />
            {history.isLoading && <p role="status">Loading gRPC {kind}s…</p>}
            {!history.isLoading && !history.error && !rows.length && (
                <p className="text-sm opacity-70">No gRPC {kind}s in this page.</p>
            )}
            {!!rows.length && (
                <div className="w-full min-w-0 overflow-x-auto">
                    <table className="table table-sm">
                        <thead>
                            <tr>
                                <th>ID / method</th>
                                <th>
                                    {kind === "recording" ? "Stream" : kind === "campaign" ? "Status" : "Criterion"}
                                </th>
                                <th>
                                    {kind === "recording"
                                        ? "gRPC status"
                                        : kind === "campaign"
                                          ? "Execution"
                                          : "Confirmation"}
                                </th>
                                <th>
                                    {kind === "recording"
                                        ? "Request / response messages"
                                        : kind === "campaign"
                                          ? "Findings"
                                          : "Reproduction"}
                                </th>
                                <th>Created</th>
                            </tr>
                        </thead>
                        <tbody>
                            {rows.map((row) => (
                                <tr key={row.id}>
                                    <td>
                                        <Link
                                            className="link link-primary font-mono text-xs"
                                            to={`/grpc/${kind}s/${row.id}`}
                                            state={returnState}
                                        >
                                            {row.id.slice(0, 8)}
                                        </Link>
                                        <p className="font-mono text-xs max-w-xs truncate" title={row.method}>
                                            {row.method}
                                        </p>
                                    </td>
                                    <SummaryCells kind={kind} item={row} />
                                    <td className="whitespace-nowrap text-xs">
                                        {new Date(row.created_at).toLocaleString()}
                                    </td>
                                </tr>
                            ))}
                        </tbody>
                    </table>
                </div>
            )}
            <Pagination
                offset={offset}
                limit={20}
                hasMore={rows.length === 20 && offset + 20 <= 1000000}
                onPageChange={setOffset}
            />
        </div>
    );
}

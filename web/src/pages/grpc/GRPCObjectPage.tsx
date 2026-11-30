import { useState } from "react";
import { Link, useLocation, useParams } from "react-router-dom";
import { useGRPCAction, useGRPCObject } from "@/hooks/grpc";
import { grpcHistoryBackTo } from "@/hooks/grpcHistoryState";
import { ActionError } from "@/components/ActionError";
import { ReportExport } from "@/components/ReportExport";
import { GRPCDetailViewer } from "@/components/grpc/GRPCDetailViewer";
import { GRPCRunSummary } from "@/components/grpc/GRPCRunSummary";
import { GRPCTLSFields } from "@/components/grpc/GRPCConnectionFields";
import { GRPCActionFeedback, GRPCState, GRPCStatGrid } from "@/components/grpc/GRPCShared";
import type { GRPCCampaign, GRPCFinding, GRPCKind, GRPCRecording, GRPCTLS } from "@/types/grpc";
import { grpcIDPattern, grpcShape, grpcStatus, validateGRPCID, validateGRPCTLS } from "@/utils/grpc";

// Stored replay keeps private requests on the server and requires fresh TLS material.
function StoredAction({
    kind,
    id,
    unavailable,
    terminal,
}: {
    kind: GRPCKind;
    id: string;
    unavailable: boolean;
    terminal: boolean;
}) {
    const action = useGRPCAction(kind === "campaign" ? "stop" : "keyed", `${kind}:${id}`);
    const [tls, setTLS] = useState<GRPCTLS>({});
    const [schemaID, setSchemaID] = useState("");
    const [error, setError] = useState<Error | null>(null);
    // A finished run can still return the durable receipt of an uncertain Stop.
    const disabled = unavailable || (terminal && !action.unknown);
    const label =
        kind === "recording"
            ? "Replay saved gRPC recording"
            : kind === "finding"
              ? "Reproduce gRPC finding"
              : "Stop gRPC campaign";
    return (
        <section aria-label={label} className="border border-base-300 rounded-box p-4 space-y-4 min-w-0">
            <h2 className="font-semibold text-lg">{label}</h2>
            <p className="text-sm opacity-70">
                {kind === "recording"
                    ? "Sends the original saved messages and metadata to the recorded destination. Incomplete recordings cannot be replayed. The operation returns a new recording."
                    : kind === "finding"
                      ? "Replays the saved control and mutated candidate to test the protocol criterion. This produces target traffic and updates the stored reproduction result; it does not prove a vulnerability."
                      : "Requests cancellation and follows the accepted stop operation. Refresh the campaign to see its final status."}
            </p>
            <form
                autoComplete="off"
                onInvalidCapture={(event) => (event.target as Element).closest("details")?.setAttribute("open", "")}
                onSubmit={(event) => {
                    event.preventDefault();
                    void (async () => {
                        if (action.locked || disabled) return;
                        setError(null);
                        try {
                            validateGRPCTLS(tls);
                            if (schemaID) validateGRPCID(schemaID, "Schema override");
                            const path = `/grpc/${kind}s/${encodeURIComponent(id)}/${kind === "campaign" ? "stop" : kind === "recording" ? "replay" : "reproduce"}`;
                            const body =
                                kind === "campaign"
                                    ? {}
                                    : { tls, ...(kind === "recording" && schemaID ? { schema_id: schemaID } : {}) };
                            if (await action.run(path, body)) setTLS({});
                        } catch (cause) {
                            setError(cause as Error);
                        }
                    })();
                }}
                className="space-y-3"
            >
                <fieldset disabled={action.locked || disabled} className="space-y-3 min-w-0">
                    {kind === "recording" && (
                        <label className="block text-sm">
                            Schema override (optional)
                            <input
                                aria-label="Replay recording schema override"
                                pattern={grpcIDPattern}
                                className="input input-sm w-full"
                                value={schemaID}
                                onChange={(event) => setSchemaID(event.target.value)}
                            />
                        </label>
                    )}
                    {kind !== "campaign" && <GRPCTLSFields value={tls} onChange={setTLS} />}
                    <button
                        type="submit"
                        className={`btn btn-sm ${kind === "campaign" ? "btn-error" : "btn-primary"}`}
                        disabled={action.locked || disabled}
                    >
                        {action.pending ? "Submitting…" : label}
                    </button>
                </fieldset>
            </form>
            <ActionError error={error} action="Check gRPC action settings" />
            <GRPCActionFeedback action={action} />
        </section>
    );
}

// Resource cards render summary fields before explicit, bounded message inspection.
export function GRPCObjectPage({ kind }: { kind: GRPCKind }) {
    const { id = "" } = useParams();
    return <GRPCObjectWorkspace key={`${kind}:${id}`} kind={kind} id={id} />;
}

function GRPCObjectWorkspace({ kind, id }: { kind: GRPCKind; id: string }) {
    const location = useLocation();
    const back = grpcHistoryBackTo(kind, location.state);
    const query = useGRPCObject(kind, id);
    const data = query.data;
    const unavailable = query.isLoading ? (
        <p role="status">Loading gRPC {kind}…</p>
    ) : (
        <div className="space-y-3">
            <Link className="link" to={back.to} state={back.state}>
                Back to gRPC {kind}s
            </Link>
            <ActionError error={query.error} action={`Could not load gRPC ${kind}`} />
            <button
                className="btn btn-sm"
                onClick={() => {
                    void query.refetch();
                }}
            >
                Retry gRPC {kind}
            </button>
        </div>
    );
    const recording = kind === "recording" ? (data as GRPCRecording) : undefined;
    const campaign = kind === "campaign" ? (data as GRPCCampaign) : undefined;
    const finding = kind === "finding" ? (data as GRPCFinding) : undefined;
    return (
        <div className="space-y-6 min-w-0">
            {data ? (
                <>
                    <header className="ff-page-header">
                        <div className="min-w-0">
                            <p className="ff-page-eyebrow">
                                {kind === "recording"
                                    ? "01 / RECORDING · GRPC"
                                    : kind === "campaign"
                                      ? "02 / CAMPAIGN · GRPC"
                                      : "03 / FINDING · GRPC"}
                            </p>
                            <h1 className="text-2xl font-bold">gRPC {kind}</h1>
                            <p className="ff-page-intro font-mono break-all">{data.method}</p>
                        </div>
                        <div className="ff-page-actions">
                            <Link className="btn btn-sm" to={back.to} state={back.state}>
                                Back to gRPC {kind}s
                            </Link>
                            <button
                                type="button"
                                className="btn btn-sm"
                                disabled={query.isFetching}
                                onClick={() => {
                                    void query.refetch();
                                }}
                            >
                                Refresh gRPC {kind}
                            </button>
                        </div>
                    </header>
                    <ActionError error={query.error} action={`Could not refresh gRPC ${kind}`} />
                </>
            ) : (
                unavailable
            )}
            <section
                hidden={!data}
                aria-label={`gRPC ${kind} summary`}
                className="border border-base-300 rounded-box p-4 space-y-3 min-w-0"
            >
                {data && (
                    <>
                        <h2 className="font-semibold text-lg">Summary</h2>
                        <p className="font-mono text-xs break-all">{data.id}</p>
                        <p className="font-mono text-sm break-all">{data.method}</p>
                        <p className="text-xs opacity-70">Created: {new Date(data.created_at).toLocaleString()}</p>
                        <p className="text-sm break-all">
                            Schema:{" "}
                            {data.schema_id ? (
                                <Link className="link" to={`/grpc/schemas/${data.schema_id}`}>
                                    {data.schema_id}
                                </Link>
                            ) : (
                                "Unavailable; supply an explicit schema for replay."
                            )}
                        </p>
                    </>
                )}
                {recording && (
                    <>
                        <p className="text-sm">
                            {recording.streaming_shape_known
                                ? grpcShape(recording)
                                : "Stream shape unavailable without a schema"}{" "}
                            · {grpcStatus(recording.status_code)} · {recording.duration_ms} ms
                        </p>
                        <p className="text-sm">
                            Messages: {recording.request_messages} request / {recording.response_messages} response ·
                            Bytes: {recording.request_bytes} request / {recording.response_bytes} response
                        </p>
                        {recording.incomplete ? (
                            <p role="status" className="text-warning text-sm">
                                Incomplete recording. Replay and campaign seeding are unavailable.
                            </p>
                        ) : (
                            <Link
                                className="btn btn-sm"
                                to={`/grpc/campaigns/new?recording_id=${id}${recording.schema_id ? `&schema_id=${recording.schema_id}` : ""}`}
                            >
                                Create campaign from recording
                            </Link>
                        )}
                    </>
                )}
                {campaign && (
                    <>
                        <GRPCState status={campaign.status} />
                        <dl className="grid grid-cols-2 sm:grid-cols-4 gap-3 text-sm">
                            {[
                                ["Mutation tests", campaign.tests],
                                ["Issued RPCs", campaign.calls_issued],
                                ["RPC budget", campaign.max_rpcs],
                                ["Findings", campaign.findings],
                            ].map(([label, value]) => (
                                <div key={label}>
                                    <dt className="opacity-70">{label}</dt>
                                    <dd>{value}</dd>
                                </div>
                            ))}
                        </dl>
                        <p className="text-xs opacity-70">
                            Counts include baseline, candidate and confirmation traffic. Active campaigns poll every 1.5
                            seconds.
                        </p>
                        <GRPCStatGrid stats={campaign.stats} />
                        {campaign.error_code && (
                            <p role="status" className="text-error text-sm">
                                Campaign error: {campaign.error_code}
                            </p>
                        )}
                    </>
                )}
                {finding && (
                    <>
                        <p className="text-sm">
                            {finding.confirmed ? "Confirmed protocol anomaly" : "Unconfirmed protocol anomaly"}. This
                            classification does not establish a vulnerability.
                        </p>
                        <p className="text-sm break-all">
                            Criterion: {finding.criterion.kind}
                            {finding.criterion.kind === "GRPC_STATUS_CHANGE"
                                ? ` · ${grpcStatus(finding.criterion.status_code ?? 0)}`
                                : ""}
                        </p>
                        <p className="text-sm break-all">
                            Mutation: {finding.operator}
                            {finding.field ? ` · field ${finding.field}` : ""}
                        </p>
                        <p className="text-sm">
                            Confirmation: {finding.matched}/{finding.runs} matched runs.
                        </p>
                        <p role="status" className="text-sm">
                            Reproduction:{" "}
                            {finding.reproduced === null || finding.reproduced === undefined
                                ? "not requested or no terminal result"
                                : finding.reproduced
                                  ? "matched"
                                  : "did not match"}{" "}
                            · {finding.reproduction_calls} issued RPCs.
                        </p>
                        <GRPCStatGrid stats={finding.reproduction_stats} />
                        {finding.evidence_truncated && (
                            <p role="status" className="text-warning text-sm">
                                Captured evidence is truncated.
                            </p>
                        )}
                        <Link className="link" to={`/grpc/campaigns/${finding.campaign_id}`}>
                            Open parent campaign
                        </Link>
                    </>
                )}
                {kind === "campaign" && (
                    <div className="flex gap-2 flex-wrap">
                        {campaign && (
                            <Link className="btn btn-sm" to={`/grpc/findings?campaign_id=${id}`}>
                                View gRPC campaign findings
                            </Link>
                        )}
                        <ReportExport mode="campaign" campaignId={id} protocol="grpc" available={!!campaign} />
                    </div>
                )}
            </section>
            {/* Keep command identity and user-entered settings while the card reloads. */}
            <div
                hidden={!data}
                className={
                    data ? "grid xl:grid-cols-[minmax(0,1.4fr)_minmax(20rem,1fr)] gap-5 items-start min-w-0" : undefined
                }
            >
                <div className="min-w-0 space-y-5">
                    {campaign && <GRPCRunSummary campaign={campaign} />}
                    {(recording || finding) && <GRPCDetailViewer kind={recording ? "recording" : "finding"} id={id} />}
                </div>
                <StoredAction
                    kind={kind}
                    id={id}
                    unavailable={!data || !!recording?.incomplete}
                    terminal={!!campaign && campaign.status !== "RUNNING"}
                />
            </div>
        </div>
    );
}

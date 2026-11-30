import { Link } from "react-router-dom";
import type { GRPCCampaign } from "@/types/grpc";
import { runCompletionLabel } from "@/utils/runCompletion";
import { formatDateTime } from "@/components/TimeAgo";

// One native campaign is one run; only explicitly saved parameters describe its inputs.
export function GRPCRunSummary({ campaign }: { campaign: GRPCCampaign }) {
    const run = campaign.run;
    return (
        <section aria-label="gRPC run details" className="border border-base-300 rounded-box p-4 space-y-4 min-w-0">
            <h3 className="font-semibold">Run details</h3>
            <p className="text-sm opacity-70">Each native gRPC campaign represents one run.</p>
            <dl className="grid grid-cols-1 sm:grid-cols-2 gap-3 text-sm">
                <div>
                    <dt className="opacity-70">Started</dt>
                    <dd>{campaign.started_at ? formatDateTime(campaign.started_at) : "Not recorded"}</dd>
                </div>
                <div>
                    <dt className="opacity-70">Finished</dt>
                    <dd>{campaign.finished_at ? formatDateTime(campaign.finished_at) : "Not recorded"}</dd>
                </div>
                <div>
                    <dt className="opacity-70">Completion reason</dt>
                    <dd>{runCompletionLabel(campaign.completion_reason)}</dd>
                </div>
            </dl>
            {!run ? (
                <p role="status" className="text-sm opacity-70">
                    Saved run parameters are unavailable. Older campaigns do not include them.
                </p>
            ) : (
                <>
                    <h4 className="font-medium">Saved run parameters</h4>
                    <dl className="grid grid-cols-1 sm:grid-cols-2 gap-3 text-sm">
                        <div>
                            <dt className="opacity-70">Run ID</dt>
                            <dd className="font-mono text-xs break-all">{run.id}</dd>
                        </div>
                        <div>
                            <dt className="opacity-70">Seed</dt>
                            <dd className="font-mono break-all">{run.seed}</dd>
                        </div>
                        <div>
                            <dt className="opacity-70">Configuration format version</dt>
                            <dd>{run.config_version}</dd>
                        </div>
                        <div>
                            <dt className="opacity-70">Algorithm version</dt>
                            <dd className="break-all">{run.algorithm_version}</dd>
                        </div>
                        <div className="sm:col-span-2">
                            <dt className="opacity-70">Schema fingerprint</dt>
                            <dd className="font-mono text-xs break-all">{run.schema_digest}</dd>
                        </div>
                        <div className="sm:col-span-2">
                            <dt className="opacity-70">Recording input</dt>
                            <dd>
                                {run.recording_id ? (
                                    <Link
                                        className="link font-mono text-xs break-all"
                                        to={`/grpc/recordings/${run.recording_id}`}
                                    >
                                        {run.recording_id}
                                    </Link>
                                ) : (
                                    "Not used"
                                )}
                            </dd>
                        </div>
                        <div className="sm:col-span-2">
                            <dt className="opacity-70">Mutation operators</dt>
                            <dd className="break-words">
                                {run.operators?.length
                                    ? run.operators.map((operator) => operator.replace(/_/g, " ")).join(", ")
                                    : "None recorded"}
                            </dd>
                        </div>
                        <div>
                            <dt className="opacity-70">Maximum mutation tests</dt>
                            <dd>{run.max_tests}</dd>
                        </div>
                        <div>
                            <dt className="opacity-70">RPC budget</dt>
                            <dd>{run.max_rpcs}</dd>
                        </div>
                        <div>
                            <dt className="opacity-70">Duration limit (seconds)</dt>
                            <dd>{run.duration_sec}</dd>
                        </div>
                        <div>
                            <dt className="opacity-70">RPCs per second</dt>
                            <dd>{run.rps}</dd>
                        </div>
                        <div>
                            <dt className="opacity-70">Confirmation runs</dt>
                            <dd>{run.confirm_runs}</dd>
                        </div>
                        <div>
                            <dt className="opacity-70">Call mode</dt>
                            <dd>{run.stream ? "Streaming" : "Unary"}</dd>
                        </div>
                        <div>
                            <dt className="opacity-70">Input messages</dt>
                            <dd>{run.request_messages}</dd>
                        </div>
                        <div>
                            <dt className="opacity-70">Input bytes</dt>
                            <dd>{run.request_bytes}</dd>
                        </div>
                    </dl>
                </>
            )}
        </section>
    );
}

import type { EvidenceBody, EvidenceRequest, EvidenceResponse, Finding } from "@/types/api";
import { useFindingEvidence } from "@/hooks/queries";
import { ActionError } from "./ActionError";
import { FindingObservationSummary } from "./FindingObservationSummary";

// Body states and capture truncation stay explicit; omitted values are never restored.
function EvidenceBodyView({ body }: { body: EvidenceBody }) {
    return (
        <div className="text-xs space-y-1">
            <p>
                Body state: <span className="font-mono">{body.state}</span> · Captured bytes: {body.captured_bytes}
            </p>
            <p>Capture truncated: {body.truncated ? "Yes" : "No"}</p>
            {body.json_shape && (
                <>
                    <p>JSON shape (values omitted)</p>
                    <pre className="whitespace-pre-wrap break-all bg-base-300 rounded p-2">{body.json_shape}</pre>
                </>
            )}
            {!!body.diagnostics?.length && <p>Observed markers: {body.diagnostics.join(", ")}</p>}
        </div>
    );
}

// Observed bytes and response completeness never come from a bounded captured prefix.
function ResponseObservation({
    value,
}: {
    value: { observed_bytes?: number; header_count?: number; content_type?: string; response_complete?: boolean };
}) {
    return (
        <p className="text-xs break-words">
            Observed bytes: {value.observed_bytes ?? "Unavailable"} · Header count:{" "}
            {value.header_count ?? "Unavailable"}
            {value.content_type && <> · Content type: {value.content_type}</>}
            {"response_complete" in value && (
                <>
                    {" "}
                    · Response complete:{" "}
                    {value.response_complete === undefined ? "Not recorded" : value.response_complete ? "Yes" : "No"}
                </>
            )}
        </p>
    );
}

function RequestView({ title, request }: { title: string; request?: EvidenceRequest }) {
    return (
        <section aria-label={title} className="border border-base-300 rounded-box p-3 space-y-2 min-w-0">
            <h3 className="font-semibold text-sm">{title}</h3>
            {request ? (
                <>
                    <p className="text-sm">
                        Method: {request.method} · Path segments: {request.path_segments} · Query parameters:{" "}
                        {request.query_parameters}
                    </p>
                    <p className="text-xs">Header names: {request.header_names?.join(", ") || "None retained"}</p>
                    <p className="text-xs break-all">
                        Source: {request.source} · Exchange index: {request.exchange_index}
                    </p>
                    <EvidenceBodyView body={request.body} />
                </>
            ) : (
                <p className="text-sm opacity-70">{title} unavailable.</p>
            )}
        </section>
    );
}

function ResponseView({ title, response }: { title: string; response?: EvidenceResponse }) {
    return (
        <section aria-label={title} className="border border-base-300 rounded-box p-3 space-y-2 min-w-0">
            <h3 className="font-semibold text-sm">{title}</h3>
            {response ? (
                <>
                    <p className="text-sm">
                        HTTP status: {response.status > 0 ? response.status : "Unavailable"} · Duration:{" "}
                        {response.duration_ms} ms
                    </p>
                    <p className="text-xs break-all">
                        Source: {response.source} · Exchange index: {response.exchange_index}
                    </p>
                    <ResponseObservation value={response} />
                    <EvidenceBodyView body={response.body} />
                </>
            ) : (
                <p className="text-sm opacity-70">{title} unavailable. No response is inferred from another run.</p>
            )}
        </section>
    );
}

export function FindingEvidenceViewer({
    findingId,
    finding,
}: {
    findingId: string;
    finding?: Pick<Finding, "mutation_type" | "minimized">;
}) {
    const query = useFindingEvidence(findingId);
    const evidence = query.data;
    return (
        <section aria-labelledby="finding-evidence-title" className="card bg-base-200">
            <div className="card-body p-4 space-y-3">
                <div className="flex items-center justify-between gap-3 flex-wrap">
                    <h2 id="finding-evidence-title" className="font-semibold">
                        Finding evidence
                    </h2>
                    <button
                        type="button"
                        className="btn btn-ghost btn-xs"
                        onClick={() => {
                            void query.refetch();
                        }}
                        disabled={query.isFetching}
                    >
                        Refresh evidence
                    </button>
                </div>
                <p className="text-sm opacity-70">
                    Redacted observations with their original sources. Evidence availability does not confirm a
                    vulnerability. Historical seed responses are not live control measurements.
                </p>
                {query.isLoading && <p role="status">Loading evidence…</p>}
                <ActionError error={query.error} action="Could not load evidence" />
                {evidence && (
                    <>
                        <FindingObservationSummary evidence={evidence} finding={finding} />
                        <details className="rounded-box border border-base-300 p-3">
                            <summary className="cursor-pointer font-semibold text-sm">
                                Technical source and capture details
                            </summary>
                            <div className="space-y-3 pt-3">
                                <p className="text-sm">
                                    Evidence schema: {evidence.schema_version} · Evidence state:{" "}
                                    <strong className="font-mono">{evidence.state}</strong>
                                </p>
                                <p className="text-xs opacity-70">
                                    Captured bytes may be a bounded prefix. They are separate from observed response
                                    bytes and do not prove a complete response. Missing measurements stay unavailable.
                                </p>
                                <div className="grid lg:grid-cols-2 gap-3">
                                    <RequestView title="Original request" request={evidence.original_request} />
                                    <RequestView title="Candidate request" request={evidence.candidate_request} />
                                    <ResponseView title="Candidate response" response={evidence.candidate_response} />
                                    {evidence.original_candidate_response && (
                                        <ResponseView
                                            title="Candidate response before minimization"
                                            response={evidence.original_candidate_response}
                                        />
                                    )}
                                </div>
                            </div>
                        </details>
                        {/* Samples retain role and run instead of being merged into one baseline. */}
                        <h3 className="font-semibold text-sm">Live control and candidate measurements</h3>
                        {evidence.samples?.length ? (
                            <div className="overflow-x-auto">
                                <table className="table table-sm" aria-label="Evidence measurements">
                                    <thead>
                                        <tr>
                                            <th>Role / run</th>
                                            <th>Outcome</th>
                                            <th>HTTP status</th>
                                            <th>Duration</th>
                                            <th>Source and body</th>
                                        </tr>
                                    </thead>
                                    <tbody>
                                        {evidence.samples.map((sample, index) => (
                                            <tr key={`${sample.source}:${sample.run}:${sample.role}:${index}`}>
                                                <td>
                                                    {sample.role} / {sample.run}
                                                </td>
                                                <td>{sample.outcome}</td>
                                                <td>
                                                    {sample.status && sample.status > 0 ? sample.status : "Unavailable"}
                                                </td>
                                                <td>{sample.duration_ms} ms</td>
                                                <td>
                                                    <details>
                                                        <summary className="cursor-pointer text-xs break-all">
                                                            {sample.source}
                                                        </summary>
                                                        <ResponseObservation
                                                            value={{
                                                                ...sample,
                                                                response_complete: sample.response_complete,
                                                            }}
                                                        />
                                                        <EvidenceBodyView body={sample.body} />
                                                    </details>
                                                </td>
                                            </tr>
                                        ))}
                                    </tbody>
                                </table>
                            </div>
                        ) : (
                            <p className="text-sm opacity-70">
                                No live control or candidate measurements are available.
                            </p>
                        )}
                    </>
                )}
            </div>
        </section>
    );
}

import { useState } from "react";
import { useFindingFeatures } from "@/hooks/assessment";
import { ActionError } from "./ActionError";
import { JsonViewer } from "./JsonViewer";
import { FeatureObservations } from "./FeatureObservations";

// Prepared features describe observations; loading them starts no model or target requests.
export function FindingFeatures({ findingId }: { findingId: string }) {
    const [open, setOpen] = useState(false);
    const query = useFindingFeatures(findingId, open);
    return (
        <section aria-label="Prepared finding features" className="card bg-base-200 min-w-0">
            <div className="card-body p-4 space-y-3 min-w-0">
                <h2 className="font-semibold">Prepared finding features</h2>
                <p className="text-sm opacity-70">
                    Versioned observations for a future dataset. These are features, not an ML prediction or a security
                    verdict. Reading them starts no analysis.
                </p>
                {!open ? (
                    <button type="button" className="btn btn-sm self-start" onClick={() => setOpen(true)}>
                        Load prepared features
                    </button>
                ) : (
                    <>
                        <button
                            type="button"
                            className="btn btn-sm self-start"
                            disabled={query.isFetching}
                            onClick={() => {
                                void query.refetch();
                            }}
                        >
                            Refresh prepared features
                        </button>
                        {query.isLoading && <p role="status">Loading prepared features…</p>}
                        <ActionError error={query.error} action="Could not load prepared features" />
                        {query.data && (
                            <>
                                <p className="text-sm">Feature schema: {query.data.schema_version}</p>
                                <p className="text-xs font-mono break-all">Input SHA-256: {query.data.input_sha256}</p>
                                <FeatureObservations
                                    schemaVersion={query.data.schema_version}
                                    values={query.data.values}
                                    missing={query.data.missing}
                                />
                                <JsonViewer data={query.data.values} />
                                <p className="text-sm">
                                    Missing inputs:{" "}
                                    {query.data.missing?.length ? query.data.missing.join(", ") : "None reported"}.
                                    Missing observations are not zero values.
                                </p>
                            </>
                        )}
                    </>
                )}
            </div>
        </section>
    );
}

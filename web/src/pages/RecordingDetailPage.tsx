import { targetOrigin } from "@/utils/target";
import { useState } from "react";
import { useParams, Link } from "react-router-dom";
import { ArrowLeft } from "lucide-react";
import { useRecording, useRecordingEntries } from "@/hooks/queries";
import { RECORDING_ENTRY_PAGE_SIZE, RECORDING_PREVIEW_BODY_BYTES } from "@/api/recordings";
import { LoadingSpinner } from "@/components/LoadingSpinner";
import { ErrorAlert } from "@/components/ErrorAlert";
import { ExchangeViewer } from "@/components/ExchangeViewer";
import { formatDateTime } from "@/components/TimeAgo";
import { CURLExportButton } from "@/components/CURLExportButton";
import { RecordingPurpose } from "@/components/RecordingPurpose";
import { ActionError } from "@/components/ActionError";
import { Pagination } from "@/components/Pagination";

// A recording route owns one bounded page; changing pages releases the old read.
function RecordingEntries({ id }: { id: string }) {
    const [offset, setOffset] = useState(0);
    const entries = useRecordingEntries(id, offset);
    const page = entries.data;

    return (
        <section aria-label="Recording entries" aria-busy={entries.isFetching} className="space-y-3">
            <div className="flex flex-wrap items-center gap-3">
                <h2 className="text-lg font-semibold">Entries</h2>
                {/* Refresh only this page to discover newly appended exchanges. */}
                {!entries.error && (
                    <button
                        type="button"
                        className="btn btn-outline btn-sm"
                        onClick={() => {
                            void entries.refetch();
                        }}
                        disabled={entries.isFetching}
                    >
                        Refresh entries
                    </button>
                )}
            </div>
            <p className="text-xs opacity-70">
                Up to {RECORDING_ENTRY_PAGE_SIZE} exchanges per page. Request and response bodies are previews of up to{" "}
                {(RECORDING_PREVIEW_BODY_BYTES / 1024).toLocaleString()} KiB each; truncated previews are marked.
            </p>
            <ActionError error={entries.error} action="Could not load recording entries" />
            {entries.error && (
                <button
                    type="button"
                    className="btn btn-outline btn-sm"
                    onClick={() => {
                        void entries.refetch();
                    }}
                    disabled={entries.isFetching}
                >
                    Retry loading entries
                </button>
            )}
            {entries.isLoading && <LoadingSpinner />}
            {page && !entries.error && (
                <>
                    <p role="status" className="text-sm opacity-70">
                        {page.items.length
                            ? `Entries ${(page.offset + 1).toLocaleString()}–${(page.offset + page.items.length).toLocaleString()}.`
                            : "No entries on this page."}
                    </p>
                    <CURLExportButton
                        key={`${id}:${offset}`}
                        kind="recording"
                        id={id}
                        entries={page.items}
                        entryOffset={page.offset}
                    />
                    <ExchangeViewer key={`${id}:${offset}`} entries={page.items} entryOffset={page.offset} />
                </>
            )}
            {/* Previous remains available after a failed or pending next-page request. */}
            <nav aria-label="Recording entry pages">
                <Pagination
                    offset={offset}
                    limit={RECORDING_ENTRY_PAGE_SIZE}
                    hasMore={!entries.error && !entries.isFetching && page?.next_offset !== undefined}
                    onPageChange={setOffset}
                />
            </nav>
        </section>
    );
}

export default function RecordingDetailPage() {
    const { id } = useParams<{ id: string }>();
    const { data, isLoading, error, refetch, isFetching } = useRecording(id ?? "");

    if (!id) return <ErrorAlert message="Missing recording ID" />;
    if (isLoading) return <LoadingSpinner />;
    if (!data)
        return (
            <div className="space-y-3">
                <Link to="/recordings" className="btn btn-ghost btn-sm">
                    Back to recordings
                </Link>
                <ActionError error={error} action="Could not load recording" />
                <button
                    type="button"
                    className="btn btn-outline btn-sm"
                    disabled={isFetching}
                    onClick={() => {
                        void refetch();
                    }}
                >
                    Retry loading recording
                </button>
            </div>
        );

    return (
        <div className="space-y-6">
            <Link to="/recordings" className="btn btn-ghost btn-sm gap-1">
                <ArrowLeft size={16} />
                Back
            </Link>

            <header className="ff-page-header">
                <div className="min-w-0">
                    <p className="ff-page-eyebrow">01 / INPUT · HTTP</p>
                    <h1 className="text-2xl font-bold">Recording</h1>
                    <p className="font-mono text-xs opacity-70 break-all mt-2">{data.id}</p>
                </div>
            </header>

            <div className="grid min-w-0 gap-6 xl:grid-cols-[minmax(15rem,20rem)_minmax(0,1fr)]">
                <aside aria-label="Recording properties" className="min-w-0 space-y-4">
                    {/* Metadata */}
                    <div className="card bg-base-200">
                        <div className="card-body p-4">
                            <div className="grid grid-cols-2 xl:grid-cols-1 gap-4 text-sm">
                                <div>
                                    <span className="opacity-60">Target</span>
                                    <p className="font-mono break-all">
                                        {targetOrigin(data.target)}
                                        {data.target.path}
                                    </p>
                                </div>
                                <div>
                                    <span className="opacity-60">Schema Version</span>
                                    <p>{data.schema_version}</p>
                                </div>
                                <div>
                                    <span className="opacity-60">Entries</span>
                                    <p>{data.entry_count ?? data.entries?.length ?? 0}</p>
                                </div>
                                <div>
                                    <span className="opacity-60">Created</span>
                                    <p>{formatDateTime(data.created_at)}</p>
                                </div>
                            </div>
                        </div>
                    </div>

                    <RecordingPurpose key={id} recording={data} />

                    {error && <ActionError error={error} action="Could not refresh recording metadata" />}
                </aside>
                {/* Metadata and purpose stay independent of the bounded exchange preview. */}
                <div className="min-w-0">
                    <RecordingEntries key={id} id={id} />
                </div>
            </div>
        </div>
    );
}

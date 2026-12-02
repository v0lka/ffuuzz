import { useState } from "react";
import { Link } from "react-router-dom";
import { useCampaignDataset } from "@/hooks/assessment";
import { humanPriorityLabel, reviewLabels } from "@/types/assessment";
import { downloadBlob } from "@/utils/download";
import { ActionError } from "./ActionError";
import { Pagination } from "./Pagination";
import { FeatureObservations } from "./FeatureObservations";

// Each download contains exactly the displayed page, with no inferred full-export receipt.
export function CampaignDataset({ campaignId }: { campaignId: string }) {
    const [offset, setOffset] = useState(0), [status, setStatus] = useState(""); const query = useCampaignDataset(campaignId, offset); const rows = query.data ?? [];
    const [downloadError, setDownloadError] = useState<Error | null>(null);
    const download = () => {
        if (!query.isSuccess || query.isFetching || !rows.length) return;
        setDownloadError(null); setStatus("");
        try {
            const examples = rows.map(({ schema_version, feature_schema_version, finding_id, label, priority, review_revision, split, group_sha256, input_sha256, features, missing }) => ({ schema_version, feature_schema_version, finding_id, label, priority, review_revision, split, group_sha256, input_sha256, features, missing }));
            downloadBlob(new Blob([JSON.stringify(examples, null, 2)], { type: "application/json" }), `ffuuzz-dataset-${campaignId}-offset-${offset}.json`);
            setStatus(`Downloaded ${rows.length} examples from offset ${offset}. This file contains one page only.`);
        } catch (cause) { setDownloadError(cause instanceof Error ? cause : new Error("Could not download the dataset page.")); }
    };
    return <section aria-label="Campaign labeled dataset" className="space-y-4 min-w-0"><h2 className="font-semibold">Labeled dataset</h2><p className="text-sm opacity-70">Human true/false positive labels with versioned prepared features and optional human review priority (0 lowest, 3 highest). Missing priority is not labeled, never inferred from severity. Unknown reviews and free-form notes are excluded. This is a live paginated view, not a frozen dataset or trained model.</p>
        <div className="flex gap-2 flex-wrap"><button type="button" className="btn btn-sm" disabled={query.isFetching} onClick={() => { setStatus(""); setDownloadError(null); void query.refetch(); }}>Refresh dataset page</button><button type="button" className="btn btn-outline btn-sm" disabled={!query.isSuccess || query.isFetching || !rows.length} onClick={download}>Download dataset page (JSON)</button></div>
        <p className="text-xs opacity-70">At most 50 examples per page. A full page may have a successor; continue until no further examples are returned. Reviews can change between page reads.</p>
        {!!rows.length && <p className="text-xs opacity-70">Source feature schemas on this page: v1 (legacy) {rows.filter(row => row.feature_schema_version === 1).length} · v2 {rows.filter(row => row.feature_schema_version === 2).length}. Older review snapshots stay unchanged. Full saved-model coverage is available in ML triage.</p>}
        <ActionError error={query.error} action="Could not load labeled dataset" /><ActionError error={downloadError} action="Could not download dataset page" />{query.isLoading && <p role="status">Loading dataset page…</p>}{status && <p role="status" className="text-sm">{status}</p>}
        {query.isSuccess && !rows.length && <p role="status" className="text-sm">No labeled examples in this dataset page. No synthetic training rows are added.</p>}
        {!!rows.length && <div className="overflow-x-auto min-w-0"><table className="table table-sm" aria-label="Labeled dataset examples"><thead><tr><th>Finding</th><th>Human label / review</th><th>Human priority</th><th>Split</th><th>Schema / feature schema</th><th>Group digest</th><th>Input digest</th></tr></thead><tbody>{rows.map(row => <tr key={`${row.finding_id}:${row.review_revision}`}><td><Link className="link font-mono text-xs" to={`/findings/${row.finding_id}#review`}>{row.finding_id.slice(0, 8)}</Link></td><td>{reviewLabels[row.label]} · revision {row.review_revision}</td><td>{humanPriorityLabel(row.priority)}</td><td>{row.split}</td><td className="min-w-48">{row.schema_version} / {row.feature_schema_version}<FeatureObservations schemaVersion={row.feature_schema_version} values={row.features} missing={row.missing} label={`Dataset observations for ${row.finding_id}`} /></td><td className="font-mono text-xs" title={row.group_sha256}>{row.group_sha256.slice(0, 12)}…</td><td className="font-mono text-xs" title={row.input_sha256}>{row.input_sha256.slice(0, 12)}…</td></tr>)}</tbody></table></div>}
        <Pagination offset={offset} limit={50} hasMore={rows.length === 50 && offset + 50 <= 1_000_000} onPageChange={value => { setOffset(value); setStatus(""); setDownloadError(null); }} />
    </section>;
}

import { RecordingKindBadge } from "@/components/RecordingPurpose";
import { TimeAgo } from "@/components/TimeAgo";
import type { RecordingSession } from "@/types/api";
import { recordingSourceLabels } from "@/utils/recordingPurpose";
import { targetOrigin } from "@/utils/target";
import { Trash2 } from "lucide-react";
import { Link } from "react-router-dom";

export function RecordingsTable({
    data,
    deleting,
    onDeleteRequest,
}: {
    data: RecordingSession[] | undefined;
    deleting: boolean;
    onDeleteRequest: (id: string) => void;
}) {
    return (
        <table className="table table-sm">
            <thead>
                <tr>
                    <th>ID</th>
                    <th>Target</th>
                    <th>Purpose</th>
                    <th>Source</th>
                    <th>Entries</th>
                    <th>Created</th>
                    <th />
                </tr>
            </thead>
            <tbody>
                {data?.map((r) => (
                    <tr key={r.id} className="hover">
                        <td>
                            <Link to={`/recordings/${r.id}`} className="link font-mono text-xs opacity-70">
                                {r.id.slice(0, 8)}
                            </Link>
                        </td>
                        <td className="font-mono text-xs">
                            <Link to={`/recordings/${r.id}`} className="link link-primary font-medium break-words">
                                {targetOrigin(r.target)}
                                {r.target.path}
                            </Link>
                        </td>
                        <td>
                            <RecordingKindBadge kind={r.kind} />
                            {r.kind === "unclassified" && (
                                <Link className="link link-primary block text-xs mt-1" to={`/recordings/${r.id}`}>
                                    Choose purpose
                                </Link>
                            )}
                        </td>
                        <td className="text-xs">{recordingSourceLabels[r.source]}</td>
                        <td>{r.entry_count ?? r.entries?.length ?? 0}</td>
                        <td>
                            <TimeAgo date={r.created_at} />
                        </td>
                        <td>
                            <button
                                className="btn btn-ghost btn-xs text-error"
                                aria-label={`Delete recording ${r.id}`}
                                disabled={deleting}
                                onClick={() => onDeleteRequest(r.id)}
                            >
                                <Trash2 size={14} />
                            </button>
                        </td>
                    </tr>
                ))}
            </tbody>
        </table>
    );
}

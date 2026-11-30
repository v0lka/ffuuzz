import { useId, useState, type ReactNode } from "react";
import { Link } from "react-router-dom";
import type { RecordingSession } from "@/types/api";
import { recordingSourceLabels } from "@/utils/recordingPurpose";
import { targetAuthority } from "@/utils/target";
import { RecordingKindBadge } from "./RecordingPurpose";
import { WindowedList } from "./WindowedList";

interface Props {
    recordings: RecordingSession[];
    selectedIDs: string[];
    onToggle: (id: string) => void;
    label: string;
    height?: number;
    hasMore?: boolean;
    checkboxLabel?: (recording: RecordingSession) => string;
    showPurposeLink?: boolean;
    empty?: ReactNode;
}

// This picker owns only the view of loaded choices. Each form owns selection and input semantics.
export function RecordingPicker({
    recordings,
    selectedIDs,
    onToggle,
    label,
    height = 240,
    hasMore = false,
    checkboxLabel = (recording) => `${recording.id} ${targetAuthority(recording.target)}${recording.target.path}`,
    showPurposeLink = false,
    empty,
}: Props) {
    const [search, setSearch] = useState("");
    const helpID = useId();
    const terms = search.trim().toLowerCase().split(/\s+/).filter(Boolean);
    const visible = recordings.filter((recording) => {
        const text = [
            recording.id,
            targetAuthority(recording.target),
            recording.target.path,
            recording.source,
            recordingSourceLabels[recording.source],
        ]
            .join(" ")
            .toLowerCase();
        return terms.every((term) => text.includes(term));
    });
    const selected = new Set(selectedIDs);
    const visibleIDs = new Set(visible.map((recording) => recording.id));
    const hiddenSelected = recordings.filter(
        (recording) => selected.has(recording.id) && !visibleIDs.has(recording.id),
    ).length;

    return (
        <div className="space-y-3">
            <label className="block text-sm">
                Search loaded recordings
                <input
                    type="search"
                    aria-label="Search loaded recordings"
                    aria-describedby={helpID}
                    className="input input-bordered input-sm w-full mt-1"
                    placeholder="Host, path, recording ID or source"
                    value={search}
                    onChange={(event) => setSearch(event.target.value)}
                />
            </label>
            <p id={helpID} className="text-xs opacity-70">
                Search covers loaded recordings only.
                {hasMore && " More pages are available; load more choices below to include them."}
            </p>
            <p role="status" className="text-xs opacity-70">
                Showing {visible.length} of {recordings.length} loaded recordings · selected {selectedIDs.length}.
                {hiddenSelected > 0 && ` ${hiddenSelected} selected recording(s) are hidden by this search.`}
            </p>
            {visible.length > 0 ? (
                <WindowedList
                    items={visible}
                    label={label}
                    height={height}
                    rowHeight={80}
                    itemKey={(recording) => recording.id}
                    renderItem={(recording) => (
                        <div className="py-1">
                            <label className="flex items-start gap-2 cursor-pointer" title={checkboxLabel(recording)}>
                                <input
                                    type="checkbox"
                                    className="checkbox checkbox-sm"
                                    aria-label={checkboxLabel(recording)}
                                    checked={selected.has(recording.id)}
                                    onChange={() => onToggle(recording.id)}
                                />
                                <span className="min-w-0 text-xs">
                                    <span className="break-all line-clamp-1">
                                        <span className="font-mono">{recording.id.slice(0, 8)}</span> ·{" "}
                                        {targetAuthority(recording.target)}
                                        {recording.target.path} ({recording.entry_count ?? 0} entries)
                                    </span>
                                    <span className="flex flex-wrap gap-2 items-center mt-1">
                                        <RecordingKindBadge kind={recording.kind} />
                                        <span className="opacity-70">{recordingSourceLabels[recording.source]}</span>
                                    </span>
                                </span>
                            </label>
                            {showPurposeLink && recording.kind === "unclassified" && (
                                <Link
                                    className="link link-primary text-xs ml-6"
                                    target="_blank"
                                    rel="noreferrer"
                                    to={`/recordings/${recording.id}`}
                                >
                                    Choose purpose in a new tab
                                </Link>
                            )}
                        </div>
                    )}
                />
            ) : recordings.length > 0 ? (
                <p className="text-sm opacity-70">
                    No loaded recordings match this search. Change it{hasMore ? " or load more choices" : ""}.
                </p>
            ) : (
                empty
            )}
        </div>
    );
}

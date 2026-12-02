import { useEffect, useRef, useState } from "react";
import { useCreateFindingReview, useFindingReviews } from "@/hooks/assessment";
import { ApiClientError } from "@/api/client";
import {
    humanPriorityLabel,
    reviewLabels,
    reviewPriorityLabels,
    type ReviewLabel,
    type ReviewPriority,
} from "@/types/assessment";
import { ActionError } from "./ActionError";
import { formatDateTime } from "./TimeAgo";
import { JsonViewer } from "./JsonViewer";
import { FeatureObservations } from "./FeatureObservations";

// Human review is an independent revisioned decision; CONFIRMED means reproducibility only.
export function FindingReview({
    findingId,
    campaignId,
    initiallyOpen = false,
    visible = true,
    onDirtyChange,
}: {
    findingId: string;
    campaignId: string;
    initiallyOpen?: boolean;
    visible?: boolean;
    onDirtyChange?: (dirty: boolean) => void;
}) {
    const [open, setOpen] = useState(initiallyOpen);
    const query = useFindingReviews(findingId, open && visible);
    const save = useCreateFindingReview(findingId, campaignId);
    useEffect(() => {
        if (initiallyOpen && visible) setOpen(true);
    }, [initiallyOpen, visible]);
    const rows = query.data?.pages.flat() ?? [],
        latest = query.data?.pages[0]?.[0];
    const [revision, setRevision] = useState<number | null>(null),
        [label, setLabel] = useState<ReviewLabel | "">("");
    const [priority, setPriority] = useState<ReviewPriority | "">("");
    const [reviewer, setReviewer] = useState(""),
        [reason, setReason] = useState(""),
        [saved, setSaved] = useState<number>();
    const flight = useRef(false);
    const [savedReviewer, setSavedReviewer] = useState("");
    const dirty = label !== "" || priority !== "" || reason !== "" || reviewer !== savedReviewer;
    useEffect(() => {
        onDirtyChange?.(dirty);
    }, [dirty, onDirtyChange]);
    useEffect(
        () => () => {
            onDirtyChange?.(false);
        },
        [onDirtyChange],
    );
    useEffect(() => {
        if (query.isSuccess && revision === null) setRevision(latest?.revision ?? 0);
    }, [query.isSuccess, latest, revision]);
    const conflicted = save.error instanceof ApiClientError && save.error.code === "REVIEW_CONFLICT";
    const stale = revision !== null && revision !== (latest?.revision ?? 0);
    const bytes = (value: string) => new TextEncoder().encode(value.trim()).length;
    const problem =
        bytes(reviewer) > 128 || /\p{Cc}/u.test(reviewer.trim())
            ? "Reviewer must fit within 128 UTF-8 bytes and contain no control characters."
            : bytes(reason) > 2048
              ? "Reason must fit within 2048 UTF-8 bytes."
              : "";
    const edit = () => {
        setSaved(undefined);
        if (!save.isPending && !conflicted) save.reset();
    };
    return (
        <section id="review" aria-label="Human finding review" className="card bg-base-200 min-w-0">
            <div className="card-body p-4 space-y-3 min-w-0">
                <h2 className="font-semibold">Human finding review</h2>
                <p className="text-sm opacity-70">
                    A human true/false positive label is separate from the formal finding status, reproduction and
                    advisory model output. CONFIRMED alone is not a training label.
                </p>
                {!open ? (
                    <button type="button" className="btn btn-sm self-start" onClick={() => setOpen(true)}>
                        Open human review
                    </button>
                ) : (
                    <>
                        <button
                            type="button"
                            className="btn btn-sm self-start"
                            disabled={query.isFetching || save.isPending}
                            onClick={() => {
                                void query.refetch();
                            }}
                        >
                            Refresh review history
                        </button>
                        {query.isLoading && <p role="status">Loading review history…</p>}
                        <ActionError error={query.error} action="Could not load review history" />
                        {query.isSuccess && (
                            <p className="text-sm">
                                Saved human label:{" "}
                                <strong>{latest ? reviewLabels[latest.label] : "No human review recorded"}</strong>
                                {latest && (
                                    <>
                                        {" "}
                                        · revision {latest.revision} · {latest.reviewer} ·{" "}
                                        {formatDateTime(latest.created_at)}
                                    </>
                                )}
                            </p>
                        )}
                        {query.isSuccess && (
                            <p className="text-sm">
                                Saved human review priority: <strong>{humanPriorityLabel(latest?.priority)}</strong>
                            </p>
                        )}
                        <p className="text-xs opacity-70">
                            Reviewer is a self-declared name, not an authenticated identity. Review notes are stored in
                            history.
                        </p>
                        <p className="text-xs opacity-70">
                            A review retains the feature snapshot from its save. Later reproduction can change current
                            evidence without rewriting the reviewed example.
                        </p>
                        <p className="text-xs opacity-70">
                            True/false positive labels require a usable candidate observation. Unknown reviews are
                            excluded from the dataset. Reviewer: 1–128 UTF-8 bytes; reason: at most 2048 bytes.
                        </p>
                        <form
                            autoComplete="off"
                            onSubmit={(event) => {
                                event.preventDefault();
                                if (
                                    flight.current ||
                                    save.isPending ||
                                    revision === null ||
                                    !label ||
                                    !reviewer.trim() ||
                                    problem ||
                                    conflicted ||
                                    stale ||
                                    query.isError ||
                                    query.isFetching
                                )
                                    return;
                                flight.current = true;
                                void save
                                    .mutateAsync({
                                        label,
                                        ...(label !== "unknown" && priority !== "" ? { priority } : {}),
                                        reviewer: reviewer.trim(),
                                        reason: reason.trim(),
                                        expected_revision: revision,
                                    })
                                    .then((record) => {
                                        setRevision(record.revision);
                                        setSaved(record.revision);
                                        setSavedReviewer(reviewer);
                                        setLabel("");
                                        setPriority("");
                                        setReason("");
                                    })
                                    .catch(() => {})
                                    .finally(() => {
                                        flight.current = false;
                                    });
                            }}
                            className="space-y-3 min-w-0"
                        >
                            <fieldset
                                disabled={save.isPending || revision === null || query.isError}
                                className="space-y-3 min-w-0"
                            >
                                <label className="block text-sm">
                                    Human label
                                    <select
                                        aria-label="Human review label"
                                        required
                                        className="select w-full"
                                        value={label}
                                        onChange={(event) => {
                                            edit();
                                            const next = event.target.value as ReviewLabel;
                                            setLabel(next);
                                            if (next === "unknown" || !next) setPriority("");
                                        }}
                                    >
                                        <option value="">Choose a human label</option>
                                        {Object.entries(reviewLabels).map(([value, text]) => (
                                            <option key={value} value={value}>
                                                {text}
                                            </option>
                                        ))}
                                    </select>
                                </label>
                                <label className="block text-sm">
                                    Human review priority (optional)
                                    <select
                                        aria-label="Human review priority"
                                        className="select w-full"
                                        disabled={!label || label === "unknown"}
                                        value={priority}
                                        onChange={(event) => {
                                            edit();
                                            setPriority(
                                                event.target.value === ""
                                                    ? ""
                                                    : (Number(event.target.value) as ReviewPriority),
                                            );
                                        }}
                                    >
                                        <option value="">Not labeled</option>
                                        {Object.entries(reviewPriorityLabels).map(([value, text]) => (
                                            <option key={value} value={value}>
                                                {text}
                                            </option>
                                        ))}
                                    </select>
                                </label>
                                <p className="text-xs opacity-70">
                                    Priority is a human review order, not severity or exploitability. It is available
                                    with true/false positive labels only. Not labeled leaves this revision without
                                    priority and clears any previous priority in the current dataset.
                                </p>
                                <label className="block text-sm">
                                    Reviewer (self-declared)
                                    <input
                                        aria-label="Review author"
                                        required
                                        className="input w-full"
                                        value={reviewer}
                                        onChange={(event) => {
                                            edit();
                                            setReviewer(event.target.value);
                                        }}
                                    />
                                </label>
                                <label className="block text-sm">
                                    Reason
                                    <textarea
                                        aria-label="Review reason"
                                        rows={3}
                                        className="textarea w-full"
                                        value={reason}
                                        onChange={(event) => {
                                            edit();
                                            setReason(event.target.value);
                                        }}
                                    />
                                </label>
                                <p className="text-xs opacity-70">
                                    This draft is based on review revision {revision ?? "unavailable"}. Saving appends a
                                    review; it does not change the formal verdict.
                                </p>
                                {problem && (
                                    <p role="alert" className="text-error text-sm">
                                        {problem}
                                    </p>
                                )}
                                <button
                                    type="submit"
                                    className="btn btn-primary btn-sm"
                                    disabled={
                                        save.isPending ||
                                        !label ||
                                        !reviewer.trim() ||
                                        !!problem ||
                                        conflicted ||
                                        stale ||
                                        query.isFetching
                                    }
                                >
                                    Save human review
                                </button>
                            </fieldset>
                        </form>
                        <ActionError error={save.error} action="Could not save human review" />
                        {(conflicted || stale) && (
                            <div className="space-y-2">
                                <p role="status" className="text-warning text-sm">
                                    The saved review changed. Your draft is retained. Read the latest revision before
                                    submitting again.
                                </p>
                                <button
                                    type="button"
                                    className="btn btn-sm"
                                    disabled={query.isFetching || query.isError || !query.isSuccess}
                                    onClick={() => {
                                        setRevision(latest?.revision ?? 0);
                                        save.reset();
                                        setSaved(undefined);
                                    }}
                                >
                                    Use latest review revision ({latest?.revision ?? 0})
                                </button>
                            </div>
                        )}
                        {saved !== undefined && (
                            <p role="status" className="text-success text-sm">
                                Human review saved as revision {saved}.
                            </p>
                        )}
                        {!!rows.length && (
                            <div className="overflow-x-auto min-w-0">
                                <table className="table table-sm" aria-label="Human review history">
                                    <thead>
                                        <tr>
                                            <th>Revision / label / priority</th>
                                            <th>Reviewer / time</th>
                                            <th>Reason / reviewed features</th>
                                        </tr>
                                    </thead>
                                    <tbody>
                                        {rows.map((row) => (
                                            <tr key={row.id}>
                                                <td>
                                                    {row.revision} · {reviewLabels[row.label]}
                                                    <span className="block text-xs">
                                                        Human priority: {humanPriorityLabel(row.priority)}
                                                    </span>
                                                </td>
                                                <td>
                                                    <span className="break-all">{row.reviewer}</span>
                                                    <span className="block text-xs opacity-70">
                                                        {formatDateTime(row.created_at)}
                                                    </span>
                                                </td>
                                                <td className="min-w-40 max-w-md">
                                                    <p className="whitespace-pre-wrap break-words">
                                                        {row.reason || "No reason provided."}
                                                    </p>
                                                    {row.features && (
                                                        <details className="mt-2 min-w-0">
                                                            <summary className="cursor-pointer text-xs">
                                                                Reviewed feature snapshot
                                                            </summary>
                                                            <div className="space-y-2 mt-2 text-xs">
                                                                <p>Feature schema: {row.features.schema_version}</p>
                                                                <p className="font-mono break-all">
                                                                    Input SHA-256:{" "}
                                                                    {row.input_sha256 || row.features.input_sha256}
                                                                </p>
                                                                {row.group_sha256 && (
                                                                    <p className="font-mono break-all">
                                                                        Group SHA-256: {row.group_sha256}
                                                                    </p>
                                                                )}
                                                                <FeatureObservations
                                                                    schemaVersion={row.features.schema_version}
                                                                    values={row.features.values}
                                                                    missing={row.features.missing}
                                                                    label={`Saved review observations for revision ${row.revision}`}
                                                                />
                                                                <JsonViewer data={row.features.values} />
                                                                <p>
                                                                    Missing inputs:{" "}
                                                                    {row.features.missing?.join(", ") ||
                                                                        "None reported"}
                                                                </p>
                                                            </div>
                                                        </details>
                                                    )}
                                                </td>
                                            </tr>
                                        ))}
                                    </tbody>
                                </table>
                            </div>
                        )}
                        {query.hasNextPage && (
                            <button
                                type="button"
                                className="btn btn-sm self-start"
                                disabled={query.isFetchingNextPage}
                                onClick={() => {
                                    void query.fetchNextPage();
                                }}
                            >
                                Load older reviews
                            </button>
                        )}
                    </>
                )}
            </div>
        </section>
    );
}

import { useLayoutEffect, useRef, useState } from "react";
import type { CURLExport, Exchange } from "@/types/api";
import { getFindingCURL } from "@/api/findings";
import { getRecordingCURL } from "@/api/recordings";
import { assertCurrentAPIAccess, getAPIAccessRevision, useAPIAccessRevision } from "@/api/access";
import { decodeBodyFile, downloadBlob } from "@/utils/download";
import { ActionError } from "./ActionError";

type Props =
    | { kind: "finding"; id: string }
    | { kind: "recording"; id: string; entries: Exchange[]; entryOffset?: number };

export function CURLExportButton(props: Props) {
    const entryOffset = props.kind === "recording" ? (props.entryOffset ?? 0) : 0;
    const [index, setIndex] = useState(0);
    const [requestNumber, setRequestNumber] = useState(() => String(entryOffset + 1));
    const accessRevision = useAPIAccessRevision();
    const [preview, setResult] = useState<{ data: CURLExport; revision: number; copyStatus?: string } | null>(null);
    const result = preview?.revision === accessRevision ? preview.data : null;
    const [pending, setPending] = useState(false);
    const [error, setError] = useState<Error | null>(null);
    const requestController = useRef<AbortController | null>(null);
    // A new access or resource releases the button even if the old fetch never settles.
    useLayoutEffect(() => {
        setPending(false);
        setError(null);
        setResult(null);
        return () => {
            const old = requestController.current;
            requestController.current = null;
            old?.abort();
        };
    }, [accessRevision, props.kind, props.id, entryOffset]);
    const selectedIndex = props.kind === "recording" ? Math.min(index, Math.max(0, props.entries.length - 1)) : index;
    const validIndex =
        props.kind !== "recording" ||
        (Number.isSafeInteger(entryOffset + selectedIndex) &&
            entryOffset + selectedIndex >= 0 &&
            entryOffset + selectedIndex <= 1_000_000);
    const largeSession = props.kind === "recording" && props.entries.length > 1000;
    const validNumber =
        !largeSession ||
        (Number.isInteger(Number(requestNumber)) &&
            Number(requestNumber) >= entryOffset + 1 &&
            Number(requestNumber) <= entryOffset + props.entries.length);
    const choose = (value: number) => {
        setIndex(value);
        setRequestNumber(String(entryOffset + value + 1));
        setResult(null);
        setError(null);
    };

    // Clipboard permission failures retain a selectable plain-text command.
    const copy = async (data: CURLExport, revision: number) => {
        let copyStatus: string;
        try {
            if (!navigator.clipboard?.writeText) throw new Error("Clipboard unavailable");
            await navigator.clipboard.writeText(data.command);
            copyStatus = "cURL copied to clipboard.";
        } catch {
            copyStatus = "Could not access the clipboard. Select and copy the command below, or use Copy command.";
        }
        setResult((current) =>
            current?.data === data && current.revision === revision ? { ...current, copyStatus } : current,
        );
    };
    const load = async () => {
        if (requestController.current || !validNumber || !validIndex) return;
        const startedAt = getAPIAccessRevision();
        const controller = new AbortController();
        requestController.current = controller;
        setPending(true);
        setError(null);
        setResult(null);
        try {
            // Page positions are local; the export endpoint requires the original index.
            const data =
                props.kind === "finding"
                    ? await getFindingCURL(props.id, controller.signal)
                    : await getRecordingCURL(props.id, entryOffset + selectedIndex, controller.signal);
            if (requestController.current !== controller) return;
            assertCurrentAPIAccess(startedAt);
            if (!data.command) throw new Error("The server returned no cURL command.");
            setResult({ data, revision: startedAt });
            await copy(data, startedAt);
        } catch (cause) {
            if (requestController.current === controller)
                setError(cause instanceof Error ? cause : new Error("Could not export cURL."));
        } finally {
            if (requestController.current === controller) {
                requestController.current = null;
                setPending(false);
            }
        }
    };

    return (
        <section aria-label="cURL export" className="space-y-3">
            <div className="flex items-center gap-3 flex-wrap">
                {props.kind === "recording" && props.entries.length > 1 && (
                    <label className="text-sm">
                        cURL request
                        {/* Large sessions use direct entry selection instead of thousands of native options. */}
                        {props.entries.length > 1000 ? (
                            <>
                                <input
                                    type="number"
                                    aria-label="cURL request number"
                                    className="input input-bordered input-sm ml-2 w-28"
                                    min={entryOffset + 1}
                                    max={entryOffset + props.entries.length}
                                    step={1}
                                    value={requestNumber}
                                    disabled={pending}
                                    onChange={(event) => {
                                        setRequestNumber(event.target.value);
                                        setResult(null);
                                        setError(null);
                                        const value = Number(event.target.value);
                                        if (
                                            Number.isInteger(value) &&
                                            value >= entryOffset + 1 &&
                                            value <= entryOffset + props.entries.length
                                        )
                                            setIndex(value - entryOffset - 1);
                                    }}
                                />
                                <span className="block text-xs opacity-70 break-all">
                                    {validNumber
                                        ? `of ${(entryOffset + props.entries.length).toLocaleString()} · ${props.entries[selectedIndex]?.request.method} ${props.entries[selectedIndex]?.request.path}`
                                        : `Choose a request from ${(entryOffset + 1).toLocaleString()} to ${(entryOffset + props.entries.length).toLocaleString()}.`}
                                </span>
                            </>
                        ) : (
                            <select
                                aria-label="cURL request"
                                className="select select-bordered select-sm ml-2 max-w-full"
                                value={selectedIndex}
                                disabled={pending}
                                onChange={(event) => choose(Number(event.target.value))}
                            >
                                {props.entries.map((exchange, entryIndex) => (
                                    <option key={entryIndex} value={entryIndex}>
                                        #{entryOffset + entryIndex + 1} {exchange.request.method}{" "}
                                        {exchange.request.path}
                                    </option>
                                ))}
                            </select>
                        )}
                    </label>
                )}
                <button
                    type="button"
                    className="btn btn-outline btn-sm"
                    onClick={() => {
                        void load();
                    }}
                    disabled={
                        pending ||
                        !validNumber ||
                        !validIndex ||
                        (props.kind === "recording" && props.entries.length === 0)
                    }
                >
                    {pending ? "Preparing cURL…" : "Copy cURL"}
                </button>
                {!validIndex && (
                    <p className="text-sm opacity-70">
                        This request exceeds the cURL export limit. Use recording export to retrieve its complete data.
                    </p>
                )}
                {props.kind === "recording" && !props.entries.length && (
                    <p className="text-sm opacity-70">No recorded request is available for cURL export.</p>
                )}
            </div>
            <ActionError error={error} action="cURL export failed" />
            {result && (
                <div className="rounded-box bg-base-200 p-4 space-y-3">
                    <p className="text-xs opacity-70">
                        Review this {result.shell} command before running it. It may include captured credentials and
                        request data.
                    </p>
                    <textarea
                        aria-label="cURL command"
                        readOnly
                        value={result.command}
                        rows={5}
                        className="textarea textarea-bordered w-full font-mono text-xs"
                        onFocus={(event) => event.currentTarget.select()}
                    />
                    <button
                        type="button"
                        className="btn btn-sm"
                        onClick={() => {
                            try {
                                assertCurrentAPIAccess(accessRevision);
                                void copy(result, accessRevision);
                            } catch (cause) {
                                setError(cause instanceof Error ? cause : new Error("Could not copy cURL."));
                            }
                        }}
                    >
                        Copy command
                    </button>
                    {result.limitations?.length ? (
                        <ul aria-label="cURL limitations" className="list-disc pl-5 text-xs space-y-1">
                            {result.limitations.map((item, itemIndex) => (
                                <li key={itemIndex}>{item}</li>
                            ))}
                        </ul>
                    ) : null}
                    {result.files?.map((file, fileIndex) => (
                        <button
                            type="button"
                            key={fileIndex}
                            className="btn btn-outline btn-sm"
                            onClick={() => {
                                try {
                                    assertCurrentAPIAccess(accessRevision);
                                    downloadBlob(decodeBodyFile(file.content_b64), file.name);
                                } catch (cause) {
                                    setError(
                                        cause instanceof Error
                                            ? cause
                                            : new Error("Could not decode the request body file."),
                                    );
                                }
                            }}
                        >
                            Download request body{result.files!.length > 1 ? ` ${fileIndex + 1}` : ""}
                        </button>
                    ))}
                </div>
            )}
            {result && preview?.copyStatus && (
                <p role="status" className="text-sm">
                    {preview.copyStatus}
                </p>
            )}
        </section>
    );
}

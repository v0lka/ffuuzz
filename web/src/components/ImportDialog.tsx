import { useEffect, useRef, useState, type ChangeEvent, type FormEvent, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { useImportHAR, useImportOpenAPI, useImportRecordings } from "@/hooks/queries";
import { ApiClientError } from "@/api/client";
import { ErrorAlert } from "@/components/ErrorAlert";
import { detectImport, MAX_IMPORT_BYTES, validateImportOptions, type DetectedImport } from "@/utils/imports";
import type { ImportResult } from "@/types/api";
import { useModalDialog } from "@/hooks/useModalDialog";
import { WorkProgress } from "./WorkProgress";

interface Props {
    open: boolean;
    onClose: () => void;
}

export function ImportDialog({ open, onClose }: Props) {
    return open ? <ImportDialogContent onClose={onClose} /> : null;
}

export function ImportPanel() {
    return <ImportDialogContent inline onClose={() => {}} />;
}

function ImportFrame({
    children,
    close,
    pending,
    inline,
}: {
    children: ReactNode;
    close: () => void;
    pending: boolean;
    inline?: boolean;
}) {
    const dialog = useModalDialog(!inline);
    return inline ? (
        <section aria-label="Import recordings" className="ff-flat-form">
            {children}
        </section>
    ) : (
        <dialog
            ref={dialog}
            className="modal ff-modal"
            aria-labelledby="import-title"
            onCancel={(event) => {
                event.preventDefault();
                close();
            }}
        >
            <div className="modal-box max-w-2xl">
                <header className="ff-modal-header">
                    <h2 id="import-title" className="font-bold text-lg">
                        Import Recordings
                    </h2>
                </header>
                {children}
            </div>
            <button
                type="button"
                className="modal-backdrop"
                aria-label="Close import dialog"
                onClick={close}
                disabled={pending}
            />
        </dialog>
    );
}

function ImportDialogContent({ onClose, inline }: Pick<Props, "onClose"> & { inline?: boolean }) {
    const [file, setFile] = useState<File | null>(null);
    const [detected, setDetected] = useState<DetectedImport | null>(null);
    const [reading, setReading] = useState(false);
    const [error, setError] = useState<Error | null>(null);
    const [excludePatterns, setExcludePatterns] = useState("");
    const [baseURL, setBaseURL] = useState("");
    const [result, setResult] = useState<ImportResult | null>(null);
    const [startedAt, setStartedAt] = useState<string>();
    const input = useRef<HTMLInputElement>(null);
    const reader = useRef<FileReader | null>(null);
    const selection = useRef(0);
    const submitting = useRef(false);
    const recordingsImport = useImportRecordings();
    const harImport = useImportHAR();
    const openapiImport = useImportOpenAPI();
    const pending = recordingsImport.isPending || harImport.isPending || openapiImport.isPending;
    const optionError = detected ? validateImportOptions(detected.format, excludePatterns, baseURL) : null;

    useEffect(
        () => () => {
            selection.current++;
            reader.current?.abort();
        },
        [],
    );

    const close = () => {
        if (!submitting.current) onClose();
    };
    const reset = () => {
        selection.current++;
        reader.current?.abort();
        setFile(null);
        setDetected(null);
        setReading(false);
        setError(null);
        setResult(null);
        setStartedAt(undefined);
        setExcludePatterns("");
        setBaseURL("");
        recordingsImport.reset();
        harImport.reset();
        openapiImport.reset();
        if (input.current) input.current.value = "";
        input.current?.focus();
    };

    const handleFile = (event: ChangeEvent<HTMLInputElement>) => {
        const chosen = event.target.files?.[0];
        const currentSelection = ++selection.current;
        reader.current?.abort();
        setDetected(null);
        setResult(null);
        setStartedAt(undefined);
        setError(null);
        setReading(false);
        setFile(chosen ?? null);
        if (!chosen) return;
        if (chosen.size === 0 || chosen.size > MAX_IMPORT_BYTES) {
            setError(
                new Error(
                    chosen.size === 0
                        ? "The selected file is empty."
                        : "The selected file exceeds the 10 MiB upload limit.",
                ),
            );
            return;
        }
        setReading(true);
        const fileReader = new FileReader();
        reader.current = fileReader;
        fileReader.onload = () => {
            if (selection.current !== currentSelection) return;
            try {
                setDetected(detectImport(String(fileReader.result ?? "")));
            } catch (cause) {
                setError(cause instanceof Error ? cause : new Error("Could not read this file."));
            }
            setReading(false);
        };
        fileReader.onerror = () => {
            if (selection.current !== currentSelection) return;
            setError(new Error("Could not read the selected file. Select it again."));
            setReading(false);
        };
        fileReader.readAsText(chosen);
    };

    const handleImport = async (event: FormEvent) => {
        event.preventDefault();
        if (!file || !detected || optionError || result || submitting.current) return;
        submitting.current = true;
        setStartedAt(new Date().toISOString());
        setError(null);
        try {
            const imported =
                detected.format === "har"
                    ? await harImport.mutateAsync({ file, excludePatterns: excludePatterns.trim() })
                    : detected.format === "openapi"
                      ? await openapiImport.mutateAsync({ file, baseURL: baseURL.trim() })
                      : await recordingsImport.mutateAsync(detected.sessions ?? []);
            setResult(imported);
        } catch (cause) {
            setError(cause instanceof Error ? cause : new Error("Import failed. Check the file and try again."));
        } finally {
            submitting.current = false;
        }
    };

    return (
        <ImportFrame close={close} pending={pending} inline={inline}>
            <form
                onSubmit={(event) => {
                    void handleImport(event);
                }}
                className={`space-y-4${inline ? "" : " mt-4"}`}
            >
                {!result ? (
                    <>
                        <div className="ff-form-row">
                            <label
                                htmlFor={inline ? "import-page-file" : "import-dialog-file"}
                                className="ff-form-label"
                            >
                                {inline ? "Import file" : "File"}
                            </label>
                            <div className="min-w-0 space-y-2">
                                <div className="ff-file-picker">
                                    <label className={`ff-file-button${pending ? " is-disabled" : ""}`}>
                                        <input
                                            id={inline ? "import-page-file" : "import-dialog-file"}
                                            aria-label="HAR, OpenAPI / Swagger, or FFUUZZ file"
                                            ref={input}
                                            type="file"
                                            accept=".json,.har,.yaml,.yml"
                                            onChange={handleFile}
                                            disabled={pending}
                                            className="sr-only"
                                        />
                                        {file ? "Replace file" : "Choose file"}
                                    </label>
                                    <span className="text-sm break-all opacity-75" aria-live="polite">
                                        {file?.name ?? "No file selected"}
                                    </span>
                                </div>
                                <p className="ff-field-help text-xs">
                                    HAR, OpenAPI / Swagger, FFUUZZ JSON. Up to 10 MiB.
                                </p>
                            </div>
                        </div>
                        <div className="ff-form-row">
                            <span className="ff-form-label">Format</span>
                            <p className="text-sm py-2 opacity-75">
                                {detected
                                    ? detected.format === "har"
                                        ? "HAR"
                                        : detected.format === "openapi"
                                          ? "OpenAPI / Swagger"
                                          : "FFUUZZ JSON"
                                    : "Detected automatically after you choose a file"}
                            </p>
                        </div>
                        {!inline && (
                            <p className="text-xs opacity-70">
                                JSON or YAML. File limit: 10 MiB. Import options have a separate 16 KiB limit. Format is
                                detected from the contents.
                            </p>
                        )}
                        {reading && (
                            <p role="status" className="text-sm">
                                Reading file…
                            </p>
                        )}
                        {detected && (
                            <div role="status" className="ff-form-note text-sm space-y-1">
                                <p className="font-semibold">
                                    {detected.format === "har"
                                        ? "HAR"
                                        : detected.format === "openapi"
                                          ? "OpenAPI / Swagger"
                                          : "FFUUZZ recordings"}
                                    {detected.version ? " " + detected.version : ""} detected
                                </p>
                                {detected.format === "recordings" && (
                                    <>
                                        <p>{detected.sourceCount} session(s) ready to import</p>
                                        <p>
                                            JSON sessions without a kind keep the existing scenario behavior: their
                                            requests replay in order as one session. Set kind to independent in the file
                                            to test requests separately.
                                        </p>
                                    </>
                                )}
                                {detected.format === "har" && (
                                    <p>
                                        {detected.sourceCount} source requests. Imported as independent examples, with
                                        each request tested separately. Static assets and OPTIONS requests are filtered
                                        automatically.
                                    </p>
                                )}
                                {detected.format === "openapi" && (
                                    <p>
                                        Supports OpenAPI 3.0 / 3.1 and Swagger 2.0. Imported as independent request
                                        examples. Generated responses are examples; the campaign measures a fresh
                                        baseline.
                                    </p>
                                )}
                            </div>
                        )}
                        {detected?.format === "har" && (
                            <label className="ff-form-row">
                                <span className="ff-form-label">Exclude patterns</span>
                                <span className="space-y-2 min-w-0">
                                    <textarea
                                        aria-label="Exclude patterns"
                                        className="textarea textarea-bordered w-full font-mono text-sm"
                                        placeholder="*/health, */analytics/*"
                                        rows={3}
                                        value={excludePatterns}
                                        disabled={pending}
                                        onChange={(event) => setExcludePatterns(event.target.value)}
                                    />
                                    <span className="block text-xs opacity-70">
                                        Glob patterns matched against the path or full URL; separate with commas or new
                                        lines. Up to 64 patterns, 2 KiB each and 16 KiB in total.
                                    </span>
                                </span>
                            </label>
                        )}
                        {detected?.format === "openapi" && (
                            <label className="ff-form-row">
                                <span className="ff-form-label">Base URL override</span>
                                <span className="space-y-2 min-w-0">
                                    <input
                                        aria-label="Base URL override"
                                        type="url"
                                        className="input input-bordered w-full"
                                        placeholder="https://api.example.com/v1"
                                        value={baseURL}
                                        disabled={pending}
                                        onChange={(event) => setBaseURL(event.target.value)}
                                    />
                                    <span className="block text-xs opacity-70">
                                        Optional. Overrides the server URL in the specification.
                                    </span>
                                </span>
                            </label>
                        )}
                        {optionError && (
                            <p role="alert" className="text-error text-sm">
                                {optionError}
                            </p>
                        )}
                    </>
                ) : (
                    <div aria-live="polite" className="space-y-3">
                        <h3 className="font-semibold">
                            {result.failed ? "Import finished with errors" : "Import complete"}
                        </h3>
                        <p className="text-sm break-all">{file?.name}</p>
                        <dl className="ff-process-metrics">
                            <div>
                                <dt>Imported sessions</dt>
                                <dd className="text-xl font-semibold text-success">{result.imported}</dd>
                            </div>
                            <div>
                                <dt>Skipped sessions</dt>
                                <dd className="text-xl font-semibold">{result.skipped}</dd>
                            </div>
                            <div>
                                <dt>Failed sessions</dt>
                                <dd className="text-xl font-semibold text-error">{result.failed}</dd>
                            </div>
                            <div>
                                <dt>Filtered requests</dt>
                                <dd className="text-xl font-semibold">{result.filtered ?? 0}</dd>
                            </div>
                        </dl>
                        <p className="text-sm">
                            Sessions processed: {result.total}.
                            {result.source_entries !== undefined &&
                                " Source / generated requests: " + result.source_entries + "."}
                            {result.source_version && " Source version: " + result.source_version + "."}
                        </p>
                        {result.skipped > 0 && (
                            <p className="text-sm opacity-70">
                                Skipped sessions were already present. Importing again does not create another copy.
                            </p>
                        )}
                        {result.errors && result.errors.length > 0 && (
                            <div role="alert" className="rounded-box border border-error p-3">
                                <h4 className="font-semibold text-sm">Import errors</h4>
                                <ul className="list-disc pl-5 text-sm break-words">
                                    {result.errors.map((message, index) => (
                                        <li key={index}>{message}</li>
                                    ))}
                                </ul>
                            </div>
                        )}
                        {result.imported + result.skipped > 0 && (
                            <Link to="/recordings" className="link link-primary text-sm" onClick={onClose}>
                                View recordings
                            </Link>
                        )}
                    </div>
                )}
                {error && (
                    <ErrorAlert
                        message={error.message}
                        requestId={error instanceof ApiClientError ? error.requestId : undefined}
                    />
                )}
                {pending && (
                    <div role="status">
                        <WorkProgress
                            phase="transition"
                            since={startedAt}
                            label={
                                inline
                                    ? "Importing requests — waiting for the server's response"
                                    : "Importing… Results will appear here."
                            }
                        />
                    </div>
                )}
                <div className={inline ? "ff-flat-actions" : "modal-action flex-wrap"}>
                    {!inline && (
                        <button type="button" className="btn" onClick={close} disabled={pending}>
                            {result ? "Done" : "Cancel"}
                        </button>
                    )}
                    {result ? (
                        <button type="button" className="btn btn-primary" onClick={reset}>
                            Import another file
                        </button>
                    ) : (
                        <button
                            type="submit"
                            className="btn btn-primary"
                            disabled={!detected || reading || pending || !!optionError}
                        >
                            {pending ? "Importing…" : "Import"}
                        </button>
                    )}
                </div>
            </form>
        </ImportFrame>
    );
}

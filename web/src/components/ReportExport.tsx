import { useLayoutEffect, useRef, useState } from "react";
import type {
    CampaignReportOptions,
    FindingsExportFilter,
    ReportArtifactMode,
    ReportFormat,
    ReportPreset,
    ReportSection,
} from "@/types/api";
import { getCampaignReport } from "@/api/reports";
import { exportFindings } from "@/api/findings";
import { assertCurrentAPIAccess, getAPIAccessRevision, isAPIAuthRequired, useAPIAccessRevision } from "@/api/access";
import { useModalDialog } from "@/hooks/useModalDialog";
import { downloadBlob } from "@/utils/download";
import { ActionError } from "./ActionError";
import { mlAdvisory, mlReproduction } from "@/utils/ml";

type Props =
    | { mode: "campaign"; campaignId: string; protocol?: "http" | "grpc" }
    | { mode: "findings"; filter: FindingsExportFilter };
const sectionLabels: Record<ReportSection, string> = {
    summary: "Summary",
    findings: "Findings",
    reproduction: "Reproduction",
    evidence: "Evidence receipts",
};
const presetSections: Record<ReportPreset, ReportSection[]> = {
    full: ["summary", "findings", "reproduction", "evidence"],
    executive: ["summary"],
    technical: ["findings", "reproduction", "evidence"],
};
const formats: { value: ReportFormat; label: string }[] = [
    { value: "json", label: "JSON" },
    { value: "csv", label: "CSV" },
    { value: "markdown", label: "Markdown" },
    { value: "html", label: "HTML" },
    { value: "pdf", label: "PDF" },
];

// Server limits count UTF-8 bytes and accept plain text rather than template code.
const textBytes = (value: string) => new TextEncoder().encode(value).length;
function textProblem(value: string, limit: number): string | undefined {
    if (textBytes(value) > limit) return `Use at most ${limit} UTF-8 bytes.`;
    if (/[\p{Cc}\p{Cf}]/u.test(value)) return "Remove control and invisible formatting characters.";
}
function ReportTextField({
    label,
    value,
    limit,
    disabled,
    onChange,
}: {
    label: string;
    value: string;
    limit: number;
    disabled: boolean;
    onChange: (value: string) => void;
}) {
    const issue = textProblem(value, limit);
    const descriptionID = `report-${label.toLowerCase().replace(/[^a-z]+/g, "-")}-limit`;
    return (
        <label className="block text-sm space-y-1">
            {label}
            <input
                aria-label={label}
                aria-invalid={!!issue}
                aria-describedby={descriptionID}
                className="input input-bordered w-full"
                maxLength={limit}
                value={value}
                disabled={disabled}
                onChange={(event) => onChange(event.target.value)}
            />
            <span id={descriptionID} className={`block text-xs ${issue ? "text-error" : "opacity-70"}`}>
                {textBytes(value)}/{limit} UTF-8 bytes. {issue}
            </span>
        </label>
    );
}

function reportSourceKey(props: Props) {
    if (props.mode === "campaign") {
        return JSON.stringify(["campaign", props.protocol ?? "http", props.campaignId]);
    }
    const filter = {
        campaign_id: props.filter.campaign_id ?? "",
        type: props.filter.type ?? "",
        status: props.filter.status ?? "",
        since: props.filter.since ?? "",
        severity: props.filter.severity ?? "",
        review_label: props.filter.review_label ?? "",
        review_priority: props.filter.review_priority ?? "",
    } satisfies Record<keyof FindingsExportFilter, string>;
    return JSON.stringify(["findings", filter]);
}
export function ReportExport(props: Props & { available?: boolean }) {
    return <ReportExportOwner key={reportSourceKey(props)} {...props} />;
}
function ReportExportOwner({ available = true, ...props }: Props & { available?: boolean }) {
    const [open, setOpen] = useState(false);
    return (
        <>
            {available && (
                <button type="button" className="btn btn-outline btn-sm" onClick={() => setOpen(true)}>
                    {props.mode === "campaign" ? "Export report" : "Export findings"}
                </button>
            )}
            {open && <ReportDialog {...props} available={available} onClose={() => setOpen(false)} />}
        </>
    );
}

function ReportDialog(props: Props & { available: boolean; onClose: () => void }) {
    const dialog = useModalDialog(props.available);
    const inFlight = useRef<{ controller: AbortController; revision: number } | null>(null);
    const accessRevision = useAPIAccessRevision();
    const previousRevision = useRef(accessRevision);
    const [format, setFormat] = useState<ReportFormat>(props.mode === "campaign" ? "html" : "json");
    const [preset, setPreset] = useState<ReportPreset>("full");
    const [sections, setSections] = useState<ReportSection[]>([...presetSections.full]);
    const [artifactMode, setArtifactMode] = useState<ReportArtifactMode>("none");
    const [rawAcknowledged, setRawAcknowledged] = useState(false);
    const [title, setTitle] = useState("");
    const [author, setAuthor] = useState("");
    const [sectionTitles, setSectionTitles] = useState<Partial<Record<ReportSection, string>>>({});
    const [pending, setPending] = useState(false);
    const [error, setError] = useState<Error | null>(null);
    const [status, setStatus] = useState("");
    const [nextOffset, setNextOffset] = useState<number | null>(0);
    const [partial, setPartial] = useState(false);
    const close = () => {
        const request = inFlight.current;
        inFlight.current = null;
        request?.controller.abort();
        props.onClose();
    };
    const httpCampaign = props.mode === "campaign" && props.protocol !== "grpc";
    const textError =
        httpCampaign &&
        [
            textProblem(title, 200),
            textProblem(author, 200),
            ...sections.map((section) => textProblem(sectionTitles[section] ?? "", 120)),
        ].find(Boolean);
    const needsRawConsent = httpCampaign && artifactMode === "raw" && !rawAcknowledged;
    const changed = () => {
        setStatus("");
        setError(null);
    };
    const moveSection = (index: number, direction: number) => {
        setSections((previous) => {
            const next = [...previous];
            [next[index], next[index + direction]] = [next[index + direction]!, next[index]!];
            return next;
        });
        changed();
    };

    // Revoke old readers during commit, before a changed source becomes visible.
    useLayoutEffect(
        () => () => {
            const request = inFlight.current;
            inFlight.current = null;
            request?.controller.abort();
        },
        [],
    );

    // Release the dialog without waiting for a request from the previous access context.
    useLayoutEffect(() => {
        if (previousRevision.current === accessRevision) return;
        previousRevision.current = accessRevision;
        setRawAcknowledged(false);
        setNextOffset(0);
        setPartial(false);
        setStatus("");
        const request = inFlight.current;
        if (!request || request.revision === accessRevision) return;
        inFlight.current = null;
        request.controller.abort();
        setPending(false);
        setError(new Error("API access changed. Verify access and try again."));
    }, [accessRevision]);

    // Campaign snapshots and paginated finding previews use distinct server contracts.
    const download = async () => {
        if (
            !props.available ||
            isAPIAuthRequired() ||
            inFlight.current ||
            textError ||
            needsRawConsent ||
            (props.mode === "campaign" && sections.length === 0) ||
            (props.mode === "findings" && nextOffset === null)
        )
            return;
        const startedAt = getAPIAccessRevision();
        const request = { controller: new AbortController(), revision: startedAt };
        const { signal } = request.controller;
        inFlight.current = request;
        setPending(true);
        setError(null);
        setStatus("");
        try {
            const extension = format === "markdown" ? "md" : format;
            if (props.mode === "campaign") {
                const options: CampaignReportOptions = { format, preset, sections };
                // Private artifacts require consent for this HTTP export; gRPC keeps existing options.
                if (httpCampaign) {
                    options.artifact_mode = artifactMode;
                    if (title.trim()) options.title = title;
                    if (author.trim()) options.author = author;
                    const titles = Object.fromEntries(
                        sections
                            .filter((section) => sectionTitles[section]?.trim())
                            .map((section) => [section, sectionTitles[section]!]),
                    ) as Partial<Record<ReportSection, string>>;
                    if (Object.keys(titles).length) options.section_titles = titles;
                }
                const blob = await getCampaignReport(props.campaignId, options, props.protocol, signal);
                if (inFlight.current !== request) return;
                assertCurrentAPIAccess(startedAt);
                downloadBlob(blob, `ffuuzz-${props.campaignId}.${extension}`);
                setStatus("Campaign report downloaded. It contains the selected sections of one complete snapshot.");
                setRawAcknowledged(false);
            } else {
                if (format === "pdf") throw new Error("PDF is available through a campaign report.");
                const offset = nextOffset ?? 0;
                const batch = await exportFindings(format, props.filter, offset, signal);
                if (inFlight.current !== request) return;
                assertCurrentAPIAccess(startedAt);
                if (batch.encoding) throw new Error("The server returned an unsupported findings export encoding.");
                if (
                    batch.next_offset !== undefined &&
                    (!Number.isSafeInteger(batch.next_offset) ||
                        batch.next_offset <= offset ||
                        batch.next_offset > 1_000_000)
                ) {
                    throw new Error("The server returned an invalid next export offset.");
                }
                downloadBlob(
                    new Blob([batch.content], { type: batch.mime_type }),
                    `ffuuzz-findings-${offset}.${extension}`,
                );
                setNextOffset(batch.next_offset ?? null);
                // A bounded preview can remain incomplete without a usable cursor.
                setPartial(batch.partial === true);
                setStatus(
                    batch.next_offset !== undefined
                        ? `Findings batch downloaded. More matching findings are available at offset ${batch.next_offset}.`
                        : batch.partial
                          ? "Findings batch downloaded. This export is incomplete and no further batch is available. Narrow the filters to export the remaining findings."
                          : "Findings batch downloaded. No further matching findings were reported.",
                );
            }
        } catch (cause) {
            if (inFlight.current === request)
                setError(cause instanceof Error ? cause : new Error("Could not download the report."));
        } finally {
            if (inFlight.current === request) {
                inFlight.current = null;
                setPending(false);
            }
        }
    };

    return (
        <dialog
            ref={dialog}
            className="modal ff-modal"
            aria-labelledby="report-export-title"
            onClose={(event) => {
                if (!event.currentTarget.open && props.available && !isAPIAuthRequired()) close();
            }}
            onCancel={(event) => {
                event.preventDefault();
                close();
            }}
        >
            <div className="modal-box min-w-0 space-y-4">
                <header className="ff-modal-header">
                    <p className="ff-page-eyebrow">
                        {props.mode === "campaign" ? "CAMPAIGN / REPORT" : "FINDINGS / EXPORT"}
                    </p>
                    <h2 id="report-export-title" className="font-bold text-lg">
                        {props.mode === "campaign" ? "Export campaign report" : "Export findings"}
                    </h2>
                </header>
                <p className="text-sm opacity-70">
                    {props.mode === "campaign"
                        ? artifactMode === "none" || !httpCampaign
                            ? "Download a complete campaign snapshot, including campaigns still running. Without artifacts, evidence receipts describe saved metadata and do not verify files. Export starts no reproduction traffic."
                            : "Download one campaign snapshot. Artifact identity, publication receipt, size and SHA-256 are verified before inclusion. Missing, pending, changed or tampered files are labelled without their content. Export starts no reproduction traffic."
                        : "Exports up to 50 matching findings per file. Download subsequent batches until no further findings remain. Use a campaign report for one complete snapshot and PDF."}
                </p>
                {(httpCampaign || props.mode === "findings") && (
                    <p className="text-xs opacity-70">
                        {mlAdvisory} {mlReproduction}
                    </p>
                )}
                <label className="block text-sm space-y-2">
                    Report format
                    <select
                        aria-label="Report format"
                        className="select select-bordered w-full"
                        value={format}
                        disabled={pending}
                        onChange={(event) => {
                            setFormat(event.target.value as ReportFormat);
                            setNextOffset(0);
                            setPartial(false);
                            setStatus("");
                            setError(null);
                        }}
                    >
                        {formats
                            .filter((item) => props.mode === "campaign" || item.value !== "pdf")
                            .map((item) => (
                                <option key={item.value} value={item.value}>
                                    {item.label}
                                </option>
                            ))}
                    </select>
                </label>
                {props.mode === "campaign" && (
                    <>
                        <label className="block text-sm space-y-2">
                            Report template
                            <select
                                aria-label="Report template"
                                className="select select-bordered w-full"
                                value={preset}
                                disabled={pending}
                                onChange={(event) => {
                                    const next = event.target.value as ReportPreset;
                                    setPreset(next);
                                    setSections([...presetSections[next]]);
                                    setStatus("");
                                }}
                            >
                                <option value="full">Full</option>
                                <option value="executive">Executive</option>
                                <option value="technical">Technical</option>
                            </select>
                        </label>
                        <fieldset disabled={pending} className="space-y-2">
                            <legend className="text-sm font-semibold mb-2">Report sections</legend>
                            {(Object.keys(sectionLabels) as ReportSection[]).map((section) => (
                                <label key={section} className="flex items-center gap-2 text-sm">
                                    <input
                                        type="checkbox"
                                        aria-label={`Report section: ${sectionLabels[section]}`}
                                        className="checkbox checkbox-sm"
                                        checked={sections.includes(section)}
                                        onChange={(event) => {
                                            const checked = event.target.checked;
                                            setSections((previous) =>
                                                checked
                                                    ? [...previous, section]
                                                    : previous.filter((item) => item !== section),
                                            );
                                            setStatus("");
                                        }}
                                    />
                                    {sectionLabels[section]}
                                </label>
                            ))}
                            {sections.length > 1 && (
                                <ol aria-label="Report section order" className="space-y-1 pt-2">
                                    {sections.map((section, index) => (
                                        <li
                                            key={section}
                                            className="flex items-center justify-between flex-wrap gap-2 text-sm"
                                        >
                                            <span>
                                                {index + 1}. {sectionLabels[section]}
                                            </span>
                                            <div className="flex gap-1">
                                                <button
                                                    type="button"
                                                    className="btn btn-ghost btn-xs"
                                                    aria-label={`Move ${sectionLabels[section]} up`}
                                                    disabled={index === 0}
                                                    onClick={() => moveSection(index, -1)}
                                                >
                                                    ↑
                                                </button>
                                                <button
                                                    type="button"
                                                    className="btn btn-ghost btn-xs"
                                                    aria-label={`Move ${sectionLabels[section]} down`}
                                                    disabled={index === sections.length - 1}
                                                    onClick={() => moveSection(index, 1)}
                                                >
                                                    ↓
                                                </button>
                                            </div>
                                        </li>
                                    ))}
                                </ol>
                            )}
                        </fieldset>
                        {!sections.length && (
                            <p role="alert" className="text-sm text-error">
                                Select at least one report section.
                            </p>
                        )}
                        {httpCampaign && (
                            <>
                                <label className="block text-sm space-y-2">
                                    Artifact content
                                    <select
                                        aria-label="Report artifact content"
                                        className="select select-bordered w-full"
                                        value={artifactMode}
                                        disabled={pending}
                                        onChange={(event) => {
                                            setArtifactMode(event.target.value as ReportArtifactMode);
                                            setRawAcknowledged(false);
                                            changed();
                                        }}
                                    >
                                        <option value="none">None (metadata only)</option>
                                        <option value="redacted">Redacted artifacts</option>
                                        <option value="raw">Raw artifacts (private traffic)</option>
                                    </select>
                                </label>
                                {artifactMode === "redacted" && (
                                    <p className="text-sm">
                                        Redacted artifacts omit bodies, credentials and query values. Exact reproduction
                                        without those bodies is not possible. Paths and report headings may still
                                        contain sensitive information.
                                    </p>
                                )}
                                {artifactMode === "raw" && (
                                    <section
                                        aria-label="Raw artifact warning"
                                        className="border border-warning rounded-box p-3 space-y-3 text-sm"
                                    >
                                        <p>
                                            Raw artifacts include private requests and responses, bodies, cookies and
                                            authorization credentials. Review the downloaded file before sharing it.
                                        </p>
                                        <label className="flex items-start gap-2">
                                            <input
                                                type="checkbox"
                                                className="checkbox checkbox-sm shrink-0"
                                                checked={rawAcknowledged}
                                                disabled={pending}
                                                onChange={(event) => setRawAcknowledged(event.target.checked)}
                                            />
                                            <span>
                                                I understand this raw report includes private traffic and credentials.
                                            </span>
                                        </label>
                                    </section>
                                )}
                                {artifactMode !== "none" && (
                                    <p className="text-xs opacity-70">
                                        Reports with artifacts are limited to 100 findings, 4 MiB of input artifacts and
                                        8 MiB of output. Exceeding a limit rejects the entire export (413); no partial
                                        report is downloaded.
                                    </p>
                                )}
                                <details className="border border-base-300 rounded-box p-3 space-y-3">
                                    <summary className="cursor-pointer text-sm font-semibold">
                                        Report headings and author
                                    </summary>
                                    <p className="text-xs opacity-70">
                                        Optional plain text; leave blank to use the report defaults. Limits count UTF-8
                                        bytes.
                                    </p>
                                    <ReportTextField
                                        label="Report title"
                                        value={title}
                                        limit={200}
                                        disabled={pending}
                                        onChange={(value) => {
                                            setTitle(value);
                                            changed();
                                        }}
                                    />
                                    <ReportTextField
                                        label="Report author"
                                        value={author}
                                        limit={200}
                                        disabled={pending}
                                        onChange={(value) => {
                                            setAuthor(value);
                                            changed();
                                        }}
                                    />
                                    {sections.map((section) => (
                                        <ReportTextField
                                            key={section}
                                            label={`${sectionLabels[section]} section title`}
                                            value={sectionTitles[section] ?? ""}
                                            limit={120}
                                            disabled={pending}
                                            onChange={(value) => {
                                                setSectionTitles((previous) => ({ ...previous, [section]: value }));
                                                changed();
                                            }}
                                        />
                                    ))}
                                </details>
                                {textError && (
                                    <p role="alert" className="text-sm text-error">
                                        Check report headings and author: {textError}
                                    </p>
                                )}
                            </>
                        )}
                    </>
                )}
                <ActionError error={error} action="Report export failed" />
                {status && (
                    <p role="status" className="text-sm">
                        {status}
                    </p>
                )}
                {pending && (
                    <p role="status" className="text-sm">
                        Preparing download…
                    </p>
                )}
                <div className="modal-action flex-wrap">
                    <button type="button" className="btn" onClick={close}>
                        {pending ? "Cancel export" : "Done"}
                    </button>
                    <button
                        type="button"
                        className="btn btn-primary"
                        onClick={() => {
                            void download();
                        }}
                        disabled={
                            pending ||
                            !!textError ||
                            needsRawConsent ||
                            (props.mode === "campaign" ? !sections.length : nextOffset === null)
                        }
                    >
                        {props.mode === "campaign"
                            ? "Download report"
                            : nextOffset === null
                              ? partial
                                  ? "Export incomplete"
                                  : "All batches downloaded"
                              : nextOffset > 0
                                ? "Download next findings batch"
                                : "Download findings batch"}
                    </button>
                </div>
            </div>
            <button type="button" className="modal-backdrop" aria-label="Close report export" onClick={close} />
        </dialog>
    );
}

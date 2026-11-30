import { useMemo } from "react";
import { alignDiffLines, prepareDiffText, type DiffLine } from "@/utils/textDiff";

export interface DiffText {
    text?: string;
    state: string;
    source?: string;
    truncated?: boolean;
}

// Tokens are React text nodes, including untrusted strings that resemble HTML.
export function JSONSyntax({ text }: { text: string }) {
    return (
        <>
            {text
                .split(
                    /("(?:\\.|[^"\\])*"\s*:|"(?:\\.|[^"\\])*"|\btrue\b|\bfalse\b|\bnull\b|-?\b\d+(?:\.\d+)?(?:[eE][+-]?\d+)?\b)/g,
                )
                .map((token, index) => {
                    const kind = token.startsWith('"')
                        ? token.trimEnd().endsWith(":")
                            ? "key"
                            : "string"
                        : /^(true|false|null)$/.test(token)
                          ? "literal"
                          : /^-?\d/.test(token)
                            ? "number"
                            : "punctuation";
                    const color = {
                        key: "text-primary",
                        string: "text-success",
                        literal: "text-secondary",
                        number: "text-info",
                        punctuation: "",
                    }[kind];
                    return (
                        <span key={index} className={color} data-json-token={kind}>
                            {token}
                        </span>
                    );
                })}
        </>
    );
}

function Cell({
    line,
    changed,
    side,
    json,
}: {
    line?: DiffLine;
    changed: boolean;
    side: "original" | "candidate";
    json: boolean;
}) {
    const change = line && changed ? (side === "original" ? "removed" : "added") : "unchanged";
    return (
        <td
            className={`align-top p-1 w-1/2 ${change === "removed" ? "bg-error/15" : change === "added" ? "bg-success/15" : ""}`}
            data-change={change}
        >
            {line && (
                <div className="flex gap-2">
                    <span
                        className="opacity-50 select-none w-7 shrink-0 text-right"
                        aria-label={`${side} line ${line.number}`}
                    >
                        {line.number}
                    </span>
                    <span className="w-3 shrink-0" aria-label={change}>
                        {changed ? (side === "original" ? "−" : "+") : " "}
                    </span>
                    <code className="whitespace-pre-wrap break-all min-w-0">
                        {json ? <JSONSyntax text={line.text} /> : line.text || " "}
                    </code>
                </div>
            )}
        </td>
    );
}

export function SideBySideDiff({
    title,
    original,
    candidate,
    originalLabel = "Original",
    candidateLabel = "Candidate",
}: {
    title: string;
    original?: DiffText;
    candidate?: DiffText;
    originalLabel?: string;
    candidateLabel?: string;
}) {
    const left = useMemo(
        () => (original?.text === undefined ? undefined : prepareDiffText(original.text, original.truncated)),
        [original],
    );
    const right = useMemo(
        () => (candidate?.text === undefined ? undefined : prepareDiffText(candidate.text, candidate.truncated)),
        [candidate],
    );
    const rows = useMemo(
        () =>
            left && right
                ? alignDiffLines(left.lines, right.lines)
                : Array.from({ length: Math.max(left?.lines.length ?? 0, right?.lines.length ?? 0) }, (_, index) => ({
                      original:
                          left?.lines[index] === undefined
                              ? undefined
                              : { text: left.lines[index]!, number: index + 1 },
                      candidate:
                          right?.lines[index] === undefined
                              ? undefined
                              : { text: right.lines[index]!, number: index + 1 },
                      changed: false,
                  })),
        [left, right],
    );
    const incomplete = !left || !right || original?.truncated || candidate?.truncated || left.limited || right.limited;
    return (
        <section aria-label={title} className="space-y-2 min-w-0">
            <h4 className="font-semibold text-sm">{title}</h4>
            <div className="grid grid-cols-2 gap-3 text-xs">
                {[
                    { label: originalLabel, value: original, prepared: left },
                    { label: candidateLabel, value: candidate, prepared: right },
                ].map(({ label, value, prepared }) => (
                    <div key={label} className="min-w-0">
                        <p className="font-semibold">{label}</p>
                        <p>State: {value?.state ?? "unavailable"}</p>
                        {value?.source && <p className="font-mono opacity-60 break-all">{value.source}</p>}
                        {!prepared && <p className="text-warning">Unavailable — no comparable text captured.</p>}
                        {(value?.truncated || prepared?.limited) && (
                            <p className="text-warning">Truncated preview — differences are partial.</p>
                        )}
                        {value?.text === "" && <p>Empty captured content.</p>}
                    </div>
                ))}
            </div>
            {rows.length > 0 && (
                <div className="overflow-auto max-h-[32rem] border border-base-300 rounded-box">
                    <table className="w-full table-fixed text-xs font-mono" aria-label={`${title} differences`}>
                        <thead className="sticky top-0 bg-base-200">
                            <tr>
                                <th scope="col" className="p-2">
                                    {originalLabel}
                                </th>
                                <th scope="col" className="p-2">
                                    {candidateLabel}
                                </th>
                            </tr>
                        </thead>
                        <tbody>
                            {rows.map((row, index) => (
                                <tr key={index}>
                                    <Cell
                                        line={row.original}
                                        changed={row.changed}
                                        side="original"
                                        json={!!left?.json}
                                    />
                                    <Cell
                                        line={row.candidate}
                                        changed={row.changed}
                                        side="candidate"
                                        json={!!right?.json}
                                    />
                                </tr>
                            ))}
                        </tbody>
                    </table>
                </div>
            )}
            <p className="text-xs opacity-70">
                {incomplete
                    ? "Comparison is incomplete; unavailable content is not treated as empty."
                    : rows.some((row) => row.changed)
                      ? "− Removed from original · + Added to candidate"
                      : "No differences in the available content."}
            </p>
        </section>
    );
}

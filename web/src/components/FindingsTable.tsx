import { Link, useLocation, useNavigate } from "react-router-dom";
import { lazy, Suspense, useEffect, useRef, useState } from "react";
import { useReproduceFinding } from "@/hooks/queries";
import { useKeyboardShortcuts } from "@/hooks/useKeyboardShortcuts";
import { ActionError } from "./ActionError";
import { FindingStatusBadge, findingTypeColors } from "@/components/StatusBadge";
import { TimeAgo } from "@/components/TimeAgo";
import { truncateMiddle, formatMutationType, findingTypeLabels } from "@/utils/formatting";
import type { Finding } from "@/types/api";
import { canReproduceFinding, isMLFinding, mlReproduction } from "@/utils/ml";
import { useMLCapabilities } from "@/hooks/mlCapabilities";
import { useSectionScroll } from "@/hooks/useSectionScroll";
import { FindingReviewSummary } from "./FindingReviewSummary";

// Artifact and clipboard tools load only when a row's actions are opened.
const FindingActionsDialog = lazy(() =>
    import("./FindingActionsDialog").then((module) => ({ default: module.FindingActionsDialog })),
);

interface FindingsTableProps {
    findings: Finding[];
    showCampaign?: boolean;
    campaignNames?: Map<string, string>;
    /** Path to return to when viewing a finding detail. Passed as location state. */
    from?: string;
}

// Compact rows keep the endpoint visible; the complete table remains opt-in.
export function FindingsTable({ findings, showCampaign = false, campaignNames, from }: FindingsTableProps) {
    const navigate = useNavigate();
    const location = useLocation();
    const returnTo = from ?? `${location.pathname}${location.search}${location.hash}`;
    const returnFor = (id: string) => `${returnTo.split("#")[0]}#finding-row-${id}`;
    useSectionScroll({ prefix: "finding-row-", ready: findings.length > 0, focus: true });
    const [fullTable, setFullTable] = useState(false);
    const [selected, setSelected] = useState<string>();
    const [actionID, setActionID] = useState<string>();
    const [queued, setQueued] = useState<Set<string>>(() => new Set());
    const flight = useRef(false);
    const reproduction = useReproduceFinding();
    const active = findings.find((finding) => finding.id === selected);
    const actionFinding = findings.find((finding) => finding.id === actionID);
    const focused = actionFinding ?? active;
    const ml = useMLCapabilities(!!focused && isMLFinding(focused.type));
    useEffect(() => {
        if (actionID && !actionFinding) setActionID(undefined);
    }, [actionID, actionFinding]);
    const isPending = (finding: Finding) =>
        queued.has(finding.id) || ["ENQUEUED", "RUNNING"].includes(finding.reproduce_status ?? "");
    useEffect(() => {
        setQueued((previous) => {
            const next = new Set(previous);
            findings.forEach((finding) => {
                if (finding.reproduce_status && !["ENQUEUED", "RUNNING"].includes(finding.reproduce_status))
                    next.delete(finding.id);
            });
            return next.size === previous.size ? previous : next;
        });
    }, [findings]);
    const reproduce = async (finding?: Finding) => {
        if (!finding || !canReproduceFinding(finding.type, ml.data) || flight.current || isPending(finding)) return;
        flight.current = true;
        try {
            await reproduction.mutateAsync({ id: finding.id, runs: 3 });
            setQueued((previous) => new Set(previous).add(finding.id));
        } catch {
            /* The mutation retains the structured API error. */
        } finally {
            flight.current = false;
        }
    };
    // Selection follows finding identity while refreshed rows retain their order.
    const move = (direction: number) => {
        const previous = findings.findIndex((finding) => finding.id === selected);
        const index =
            previous < 0
                ? direction > 0
                    ? 0
                    : findings.length - 1
                : Math.max(0, Math.min(findings.length - 1, previous + direction));
        const finding = findings[index];
        if (finding) {
            setSelected(finding.id);
            document.getElementById(`finding-row-${finding.id}`)?.scrollIntoView?.({ block: "nearest" });
        }
    };
    useKeyboardShortcuts(
        actionID
            ? {}
            : {
                  j: () => move(1),
                  k: () => move(-1),
                  r: () => {
                      void reproduce(active);
                  },
                  Enter: () => {
                      if (active) navigate(`/findings/${active.id}`, { state: { from: returnFor(active.id) } });
                  },
              },
    );
    return (
        <div className="min-w-0 space-y-2">
            <div className="ff-table-tools">
                <details className="text-xs">
                    <summary>Keyboard shortcuts</summary>
                    <p className="ff-table-hint mt-2">
                        Keys: j/k select finding · Enter view selected · r reproduce selected. Shortcuts pause in forms
                        and dialogs.
                    </p>
                </details>
                <button
                    type="button"
                    className="btn btn-ghost btn-sm"
                    aria-pressed={fullTable}
                    onClick={() => setFullTable((value) => !value)}
                >
                    Full table
                </button>
            </div>
            {findings.some((finding) => isMLFinding(finding.type)) && (
                <p className="text-xs opacity-70">{mlReproduction}</p>
            )}
            {!actionID && <ActionError error={reproduction.error} action="Reproduction failed" />}
            {queued.size > 0 && (
                <p role="status" className="text-sm">
                    Reproduction queued. Open the finding to follow its result.
                </p>
            )}
            <div className="ff-data-table min-w-0 w-full overflow-x-auto">
                <table
                    className={`table table-sm w-full ${fullTable ? "min-w-[78rem]" : "ff-findings-table"}`}
                    aria-label="Findings"
                >
                    <thead>
                        <tr>
                            {fullTable ? (
                                <>
                                    <th className="whitespace-nowrap">Status</th>
                                    <th className="whitespace-nowrap">Severity / human review</th>
                                    <th className="whitespace-nowrap">Type</th>
                                    <th className="whitespace-nowrap">LLM assessment</th>
                                    {showCampaign && <th className="whitespace-nowrap">Campaign</th>}
                                    <th className="whitespace-nowrap">Method</th>
                                    <th className="w-[30%]">Endpoint</th>
                                    <th className="whitespace-nowrap">Mutation</th>
                                    <th className="w-[30%]">Payload</th>
                                    <th className="whitespace-nowrap">When</th>
                                    <th>Actions</th>
                                </>
                            ) : (
                                <>
                                    <th scope="col">Endpoint</th>
                                    <th scope="col">Confirmation / review</th>
                                    <th scope="col">Actions</th>
                                </>
                            )}
                        </tr>
                    </thead>
                    <tbody>
                        {findings.map((f) => (
                            <tr
                                id={`finding-row-${f.id}`}
                                tabIndex={-1}
                                key={f.id}
                                aria-selected={selected === f.id}
                                className={selected === f.id ? "ff-selected-row" : "hover"}
                            >
                                {fullTable ? (
                                    <>
                                        <td className="whitespace-nowrap">
                                            <FindingStatusBadge status={f.status} />
                                        </td>
                                        <td className="min-w-40 space-y-2">
                                            <p className="text-xs">Severity: {f.severity || "Not assigned"}</p>
                                            <FindingReviewSummary review={f.human_review} compact />
                                        </td>
                                        <td className="whitespace-nowrap">
                                            <Link
                                                to={`/findings/${f.id}`}
                                                state={{ from: returnFor(f.id) }}
                                                className="link link-primary"
                                            >
                                                <span className={`badge badge-sm ${findingTypeColors[f.type]}`}>
                                                    {findingTypeLabels[f.type]}
                                                </span>
                                            </Link>
                                        </td>
                                        <td className="whitespace-nowrap">
                                            {f.llm_analysis ? (
                                                <span
                                                    className={`badge badge-sm ${f.llm_analysis.classification.toUpperCase() === "NO VULNERABILITY" ? "badge-ghost" : "badge-success"}`}
                                                    title={`LLM triage: ${f.llm_analysis.classification.toUpperCase()}`}
                                                >
                                                    {f.llm_analysis.classification.toUpperCase()}{" "}
                                                    <span className="opacity-60 text-[10px]">LLM</span>
                                                </span>
                                            ) : (
                                                <span className="opacity-50">—</span>
                                            )}
                                        </td>
                                        {showCampaign && (
                                            <td className="whitespace-nowrap max-w-[8rem] overflow-hidden text-ellipsis">
                                                <Link
                                                    to={`/campaigns/${f.campaign_id}`}
                                                    className="link link-primary text-xs"
                                                >
                                                    {campaignNames?.get(f.campaign_id) ?? f.campaign_id.slice(0, 8)}
                                                </Link>
                                            </td>
                                        )}
                                        <td className="font-mono text-xs whitespace-nowrap">{f.method}</td>
                                        <td className="w-[30%] max-w-0">
                                            <div
                                                className="font-mono text-xs overflow-hidden whitespace-nowrap text-ellipsis"
                                                title={f.endpoint}
                                            >
                                                {f.endpoint}
                                            </div>
                                        </td>
                                        <td className="font-mono text-xs whitespace-nowrap" title={f.mutation_type}>
                                            {truncateMiddle(formatMutationType(f.mutation_type), 18)}
                                        </td>
                                        <td className="w-[30%] max-w-0">
                                            <div
                                                className="font-mono text-xs overflow-hidden whitespace-nowrap text-ellipsis"
                                                title={f.mutation_payload || "-"}
                                            >
                                                {f.mutation_payload || "-"}
                                            </div>
                                        </td>
                                        <td className="whitespace-nowrap">
                                            <TimeAgo date={f.created_at} />
                                        </td>
                                        <td>
                                            <button
                                                type="button"
                                                className="btn btn-ghost btn-xs"
                                                aria-label={`Actions for finding ${f.id}`}
                                                onClick={() => {
                                                    setSelected(f.id);
                                                    setActionID(f.id);
                                                }}
                                            >
                                                Actions
                                            </button>
                                        </td>
                                    </>
                                ) : (
                                    <>
                                        <td className="ff-finding-main">
                                            <Link
                                                to={`/findings/${f.id}`}
                                                state={{ from: returnFor(f.id) }}
                                                aria-label={`${f.method} ${f.endpoint}`}
                                                className="ff-endpoint-link"
                                            >
                                                <span className="ff-http-method">{f.method}</span>
                                                <span className="font-mono" title={f.endpoint}>
                                                    {f.endpoint}
                                                </span>
                                            </Link>
                                            <span className={`badge badge-sm mt-2 ${findingTypeColors[f.type]}`}>
                                                {findingTypeLabels[f.type]}
                                            </span>
                                            <details className="ff-finding-details">
                                                <summary>Details</summary>
                                                <dl>
                                                    {showCampaign && (
                                                        <div>
                                                            <dt>Campaign</dt>
                                                            <dd>
                                                                <Link
                                                                    to={`/campaigns/${f.campaign_id}`}
                                                                    className="link link-primary"
                                                                >
                                                                    {campaignNames?.get(f.campaign_id) ??
                                                                        f.campaign_id.slice(0, 8)}
                                                                </Link>
                                                            </dd>
                                                        </div>
                                                    )}
                                                    <div>
                                                        <dt>Mutation</dt>
                                                        <dd title={f.mutation_type}>
                                                            {truncateMiddle(formatMutationType(f.mutation_type), 18)}
                                                        </dd>
                                                    </div>
                                                    <div>
                                                        <dt>Payload</dt>
                                                        <dd className="font-mono" title={f.mutation_payload || "-"}>
                                                            {f.mutation_payload || "-"}
                                                        </dd>
                                                    </div>
                                                    <div>
                                                        <dt>LLM assessment</dt>
                                                        <dd>
                                                            {f.llm_analysis ? (
                                                                <span
                                                                    className={`badge badge-sm ${f.llm_analysis.classification.toUpperCase() === "NO VULNERABILITY" ? "badge-ghost" : "badge-success"}`}
                                                                    title={`LLM triage: ${f.llm_analysis.classification.toUpperCase()}`}
                                                                >
                                                                    {f.llm_analysis.classification.toUpperCase()}{" "}
                                                                    <span className="opacity-70">LLM</span>
                                                                </span>
                                                            ) : (
                                                                "Not assessed"
                                                            )}
                                                        </dd>
                                                    </div>
                                                    <div>
                                                        <dt>When</dt>
                                                        <dd>{f.created_at}</dd>
                                                    </div>
                                                    <div>
                                                        <dt>ID</dt>
                                                        <dd className="font-mono">{f.id}</dd>
                                                    </div>
                                                </dl>
                                            </details>
                                        </td>
                                        <td className="ff-finding-state">
                                            <div className="grid gap-3 sm:grid-cols-2">
                                                <div>
                                                    <FindingStatusBadge status={f.status} />
                                                    <p className="text-xs mt-2 mb-2">
                                                        Severity: {f.severity || "Not assigned"}
                                                    </p>
                                                    <div className="text-xs opacity-70 mt-2">
                                                        <TimeAgo date={f.created_at} />
                                                    </div>
                                                </div>
                                                <FindingReviewSummary review={f.human_review} compact />
                                            </div>
                                        </td>
                                        <td className="ff-finding-actions">
                                            <button
                                                type="button"
                                                className="btn btn-outline btn-sm"
                                                aria-label={`Actions for finding ${f.id}`}
                                                onClick={() => {
                                                    setSelected(f.id);
                                                    setActionID(f.id);
                                                }}
                                            >
                                                Actions
                                            </button>
                                        </td>
                                    </>
                                )}
                            </tr>
                        ))}
                    </tbody>
                </table>
            </div>
            {actionFinding && (
                <Suspense fallback={<p role="status">Loading finding actions…</p>}>
                    <FindingActionsDialog
                        key={actionFinding.id}
                        finding={actionFinding}
                        returnTo={returnFor(actionFinding.id)}
                        canReproduce={canReproduceFinding(actionFinding.type, ml.data)}
                        pending={reproduction.isPending || isPending(actionFinding)}
                        reproductionError={reproduction.variables?.id === actionFinding.id ? reproduction.error : null}
                        onClose={() => setActionID(undefined)}
                        onReproduce={() => {
                            void reproduce(actionFinding);
                        }}
                    />
                </Suspense>
            )}
        </div>
    );
}

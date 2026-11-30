import type { LLMAnalysis } from "@/types/api";
import type { FindingAnalysisAttempt } from "@/types/assessment";
import { formatDateTime } from "./TimeAgo";
import { RootCauseAssessment } from "./RootCauseAssessment";

// Provider confidence is self-reported, not a measured probability of exploitability.
export function LLMAssessment({ analysis, attempt }: { analysis: LLMAnalysis; attempt?: FindingAnalysisAttempt }) {
    const confidence =
        Number.isFinite(analysis.confidence) && analysis.confidence >= 0 && analysis.confidence <= 1
            ? `${(analysis.confidence * 100).toFixed(0)}%`
            : "Unavailable";
    return (
        <div className="space-y-3 text-sm min-w-0">
            <div className="flex gap-2 items-center flex-wrap">
                <span className="badge badge-primary max-w-full h-auto break-words">{analysis.classification}</span>
                <span>
                    Model severity: <strong>{analysis.severity}</strong>
                </span>
                <span>Model confidence (self-reported): {confidence}</span>
            </div>
            <p className="text-xs opacity-70">
                Advisory model assessment. Confidence is not a measured probability of exploitation; the formal verdict
                and human review remain independent.
            </p>
            {(
                [
                    ["Exploitability", analysis.exploitability],
                    ["Remediation", analysis.remediation],
                    ["Description", analysis.description],
                ] as const
            ).map(
                ([label, value]) =>
                    value && (
                        <div key={label}>
                            <p className="opacity-70">{label}</p>
                            <p className="whitespace-pre-wrap break-words">{value}</p>
                        </div>
                    ),
            )}
            {/* Root-cause confidence and citations remain separate from the model's vulnerability assessment. */}
            <RootCauseAssessment value={analysis.root_cause} provenance={attempt} />
            <p className="text-xs opacity-70 break-all">
                Analyzed: {formatDateTime(analysis.analyzed_at)}
                {analysis.model_used && <> · Reported model: {analysis.model_used}</>}
            </p>
        </div>
    );
}

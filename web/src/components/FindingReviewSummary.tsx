import type { Finding } from "@/types/api";
import { humanPriorityLabel, reviewLabels } from "@/types/assessment";

export function FindingReviewSummary({
    review,
    compact = false,
}: {
    review: Finding["human_review"];
    compact?: boolean;
}) {
    if (!review) return <span className="text-sm opacity-70">Not reviewed</span>;
    return (
        <div className={compact ? "text-xs space-y-1" : "text-sm space-y-1"}>
            <span
                className={`badge badge-sm badge-outline ${review.label === "false_positive" ? "badge-ghost" : review.label === "true_positive" ? "badge-warning" : ""}`}
            >
                {reviewLabels[review.label]}
            </span>
            <p>Human priority: {humanPriorityLabel(review.priority)}</p>
            {!compact && (
                <p className="text-xs opacity-70">
                    Review revision {review.revision}. Separate from detector confirmation and severity.
                </p>
            )}
        </div>
    );
}

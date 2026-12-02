import {
    findingSeverityOptions,
    findingReviewOptions,
    findingPriorityOptions,
    type FindingFilterName,
    type FindingListFilters,
} from "@/hooks/findingListState";
import { humanPriorityLabel, reviewLabels, type ReviewLabel, type ReviewPriority } from "@/types/assessment";

export function FindingReviewFilters({
    filters,
    onChange,
}: {
    filters: FindingListFilters;
    onChange: (name: FindingFilterName, value: string) => void;
}) {
    return (
        <div
            role="group"
            aria-label="Severity and human review filters"
            className="basis-full grid grid-cols-1 gap-3 sm:grid-cols-3 [&>label]:max-w-none"
        >
            <label className="ff-list-filter">
                Severity
                <select
                    aria-label="Filter findings by severity"
                    className="select select-bordered select-sm w-full mt-1"
                    value={filters.severity}
                    onChange={(event) => onChange("severity", event.target.value)}
                >
                    <option value="">All severities</option>
                    {findingSeverityOptions.map((value) => (
                        <option key={value} value={value}>
                            {value}
                        </option>
                    ))}
                </select>
            </label>
            <label className="ff-list-filter">
                Human review
                <select
                    aria-label="Filter findings by human review"
                    className="select select-bordered select-sm w-full mt-1"
                    value={filters.review_label}
                    onChange={(event) => onChange("review_label", event.target.value)}
                >
                    <option value="">All human reviews</option>
                    {findingReviewOptions.map((value) => (
                        <option key={value} value={value}>
                            {value === "unreviewed" ? "Not reviewed" : reviewLabels[value as ReviewLabel]}
                        </option>
                    ))}
                </select>
            </label>
            <label className="ff-list-filter">
                Human priority
                <select
                    aria-label="Filter findings by human priority"
                    className="select select-bordered select-sm w-full mt-1"
                    value={filters.review_priority}
                    onChange={(event) => onChange("review_priority", event.target.value)}
                >
                    <option value="">All human priorities</option>
                    {findingPriorityOptions.map((value) => (
                        <option key={value} value={value}>
                            {value === "unassigned"
                                ? "Not assigned (includes unreviewed)"
                                : humanPriorityLabel(Number(value) as ReviewPriority)}
                        </option>
                    ))}
                </select>
            </label>
        </div>
    );
}

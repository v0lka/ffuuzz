import { useLocation, useNavigate } from "react-router-dom";
import { findingTypeLabels } from "@/utils/formatting";

export const findingSeverityOptions = ["CRITICAL", "HIGH", "MEDIUM", "LOW", "INFO"] as const;
export const findingReviewOptions = ["unreviewed", "true_positive", "false_positive", "unknown"] as const;
export const findingPriorityOptions = ["3", "2", "1", "0", "unassigned"] as const;
export type FindingFilterName = "campaign_id" | "type" | "status" | "severity" | "review_label" | "review_priority";
export type FindingListFilters = Record<FindingFilterName, string>;
export const FINDING_MAX_OFFSET = 1_000_000;

export function readFindingOffset(raw: string | null) {
    const value = raw ?? "0";
    return /^\d+$/.test(value) && Number(value) <= FINDING_MAX_OFFSET ? Number(value) : 0;
}

export function clampFindingOffset(value: number) {
    return Number.isSafeInteger(value) ? Math.max(0, Math.min(value, FINDING_MAX_OFFSET)) : 0;
}

const values: Partial<Record<FindingFilterName, readonly string[]>> = {
    type: Object.keys(findingTypeLabels),
    status: ["CONFIRMED", "UNCONFIRMED"],
    severity: findingSeverityOptions,
    review_label: findingReviewOptions,
    review_priority: findingPriorityOptions,
};
const names: FindingFilterName[] = ["campaign_id", "type", "status", "severity", "review_label", "review_priority"];

export function readFindingListState(search: string, prefix = "") {
    const params = new URLSearchParams(search);
    const filters = Object.fromEntries(
        names.map((name) => {
            const value = params.get(`${prefix}${name}`) ?? "";
            return [name, !values[name] || values[name]?.includes(value) ? value : ""];
        }),
    ) as FindingListFilters;
    const offset = readFindingOffset(params.get(`${prefix}offset`));
    return { filters, offset };
}

// Preserve unrelated views, saved resource links and repeated query parameters.
export function changeFindingListSearch(
    search: string,
    prefix: string,
    patch: Partial<FindingListFilters>,
    offset = 0,
) {
    const params = new URLSearchParams(search);
    for (const [name, value] of Object.entries(patch)) {
        const key = `${prefix}${name}`;
        if (value) params.set(key, value);
        else params.delete(key);
    }
    if (offset) params.set(`${prefix}offset`, String(offset));
    else params.delete(`${prefix}offset`);
    const query = params.toString();
    return query ? `?${query}` : "";
}

export function useFindingListState(prefix = "") {
    const location = useLocation();
    const navigate = useNavigate();
    const { filters, offset } = readFindingListState(location.search, prefix);
    const change = (patch: Partial<FindingListFilters>, nextOffset = 0) =>
        navigate(
            {
                pathname: location.pathname,
                search: changeFindingListSearch(location.search, prefix, patch, nextOffset),
                hash: "",
            },
            { state: location.state, preventScrollReset: true },
        );
    return {
        filters,
        offset,
        setFilter: (name: FindingFilterName, value: string) => change({ [name]: value }),
        clearFilters: () => change(Object.fromEntries(names.map((name) => [name, ""]))),
        setOffset: (value: number) => change({}, clampFindingOffset(value)),
        hasFilters: names.some((name) => !!filters[name]),
        request: Object.fromEntries(
            Object.entries(filters).filter(([, value]) => !!value),
        ) as Partial<FindingListFilters>,
    };
}

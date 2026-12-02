import { API_BASE, get } from "./client";
import { isFindingOccurrence, type FindingOccurrence } from "@/types/control-api.generated";

export const FINDING_OCCURRENCE_PAGE_SIZE = 20;

// A repeat links the same finding to a main run without changing its formal verdict.
export async function listFindingOccurrences(
    findingId: string,
    campaignId: string,
    offset = 0,
    signal?: AbortSignal,
): Promise<FindingOccurrence[]> {
    const rows = await get(
        `${API_BASE}/findings/${encodeURIComponent(findingId)}/occurrences`,
        { limit: FINDING_OCCURRENCE_PAGE_SIZE, offset },
        signal,
    );
    if (!Array.isArray(rows) || rows.length > FINDING_OCCURRENCE_PAGE_SIZE)
        throw new Error("The server returned an invalid finding observation page.");
    const seen = new Set<string>();
    return rows.map((row) => {
        if (
            !isFindingOccurrence(row) ||
            !row.run_id ||
            row.finding_id !== findingId ||
            row.campaign_id !== campaignId ||
            seen.has(row.run_id)
        )
            throw new Error("The observation does not match the selected finding or campaign.");
        seen.add(row.run_id);
        const { run_id, campaign_id, finding_id, first_seen_at } = row;
        return { run_id, campaign_id, finding_id, first_seen_at };
    });
}

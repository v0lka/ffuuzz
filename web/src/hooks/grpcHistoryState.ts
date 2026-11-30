import { useLocation, useSearchParams, type To } from "react-router-dom";
import type { GRPCKind } from "@/types/grpc";

export const GRPC_HISTORY_MAX_OFFSET = 1_000_000;

export function readGRPCHistoryOffset(raw: string | null) {
    const value = raw ?? "0";
    const number = Number(value);
    return /^\d+$/.test(value) && Number.isSafeInteger(number) && number <= GRPC_HISTORY_MAX_OFFSET ? number : 0;
}

function clampOffset(value: number) {
    return Number.isSafeInteger(value) ? Math.max(0, Math.min(value, GRPC_HISTORY_MAX_OFFSET)) : 0;
}

type HistorySource = { kind: GRPCKind; search: string; hash: string; state: unknown };
export type GRPCHistoryReturn = { grpcHistory: HistorySource };

function isRecord(value: unknown): value is Record<string, unknown> {
    return value !== null && typeof value === "object" && !Array.isArray(value);
}

// Return paths are derived from the resource kind, never from an arbitrary URL.
export function grpcHistoryBackTo(kind: GRPCKind, state: unknown): { to: To; state: unknown } {
    const fallback = { to: { pathname: `/grpc/${kind}s` }, state: null };
    const saved = isRecord(state) ? state.grpcHistory : undefined;
    if (
        !isRecord(saved) ||
        saved.kind !== kind ||
        typeof saved.search !== "string" ||
        (saved.search !== "" && !saved.search.startsWith("?")) ||
        saved.search.includes("#") ||
        typeof saved.hash !== "string" ||
        (saved.hash !== "" && !saved.hash.startsWith("#"))
    )
        return fallback;
    return { to: { pathname: `/grpc/${kind}s`, search: saved.search, hash: saved.hash }, state: saved.state };
}

// The URL owns applied selection; the editable campaign field stays in its form.
export function useGRPCHistoryState(kind: GRPCKind) {
    const location = useLocation();
    const [params, setParams] = useSearchParams();
    const offset = readGRPCHistoryOffset(params.get("offset"));
    // Preserve invalid saved input so the server rejects it instead of broadening the list.
    const campaignID = kind === "finding" ? (params.get("campaign_id") ?? "") : "";
    const change = (nextOffset: number, campaign?: string) => {
        const next = new URLSearchParams(params);
        if (nextOffset) next.set("offset", String(nextOffset));
        else next.delete("offset");
        if (kind === "finding" && campaign !== undefined) {
            if (campaign) next.set("campaign_id", campaign);
            else next.delete("campaign_id");
        }
        setParams(next, { state: location.state, preventScrollReset: true });
    };
    return {
        offset,
        campaignID,
        setOffset: (value: number) => change(clampOffset(value)),
        setCampaignID: (value: string) => change(0, value),
        returnState: {
            grpcHistory: { kind, search: location.search, hash: location.hash, state: location.state },
        } satisfies GRPCHistoryReturn,
    };
}

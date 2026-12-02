import type { CampaignStats } from "@/types/api";

// Legacy snapshots remain usable until a current run identity is known.
export const statsBelongToRun = (stats: CampaignStats, runId?: string) => !runId || stats.run_id === runId;

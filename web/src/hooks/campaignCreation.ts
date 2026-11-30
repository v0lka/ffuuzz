import type { CampaignCreationKind } from "@/api/campaignCreation";
import { useResourceCreation } from "./resourceCreation";
export { creationErrorMessage, type CreationAttempt } from "./resourceCreation";

export const useCampaignCreation = <K extends CampaignCreationKind>(kind: K) => useResourceCreation(kind);

import { submitResourceCreation, type ResourceCreationKind } from "./resourceCreation";
export { getCreationOperation, readCreationOperation } from "./resourceCreation";
export { operationRead as creationRead } from "./operationTransport";

export type CampaignCreationKind = Exclude<ResourceCreationKind, "start_crawl">;
export const submitCampaignCreation = (kind: CampaignCreationKind, key: string, body: string, signal?: AbortSignal) =>
    submitResourceCreation(kind, key, body, signal);

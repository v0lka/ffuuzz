import type { Operation } from "@/types/control-api.generated";

export const createdCampaignId = "70000000-0000-4000-8000-000000000001";
export const creationFixture: Operation = {
    id: "create-operation", kind: "create_campaign", status: "COMPLETED", resource_id: createdCampaignId,
    created_at: "2026-10-20T12:00:00Z", updated_at: "2026-10-20T12:00:00Z",
};

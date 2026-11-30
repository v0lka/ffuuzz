import type { Operation } from "@/types/control-api.generated";

export const campaignCommandFixture: Operation = {
    id: "operation-1", run_id: "55555555-5555-4555-8555-555555555555", kind: "start_campaign", status: "QUEUED",
    created_at: "2026-10-19T12:00:00Z", updated_at: "2026-10-19T12:00:00Z",
};
export const campaignCommandResponse = (operation: Operation = campaignCommandFixture) => new Response(JSON.stringify(operation), {
    status: 202, headers: { Location: `/api/v1/operations/${encodeURIComponent(operation.id)}` },
});

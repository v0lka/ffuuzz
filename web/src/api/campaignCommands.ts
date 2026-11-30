import { API_BASE, apiFetch } from "./client";
import type { Operation } from "@/types/control-api.generated";
import {
    acceptedOperation,
    getOperation,
    operationRead,
    operationIdentity as identity,
    readOperation,
} from "./operationTransport";

export type CampaignCommand = "start" | "stop" | "repeat";
export const operationActive = (operation?: Operation) =>
    operation?.status === "QUEUED" || operation?.status === "RUNNING";
const runIdentity = (value: string) => /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(value);

// Public receipts are checked against the action and resource being observed.
export function readCampaignOperation(
    value: unknown,
    campaignId: string,
    action: CampaignCommand,
    operationId?: string,
): Operation {
    const receipt = readOperation(value, "campaign command", operationId);
    if (
        receipt.kind !== (action === "repeat" ? "repeat_campaign_run" : `${action}_campaign`) ||
        (receipt.resource_id !== undefined && receipt.resource_id !== campaignId) ||
        (receipt.run_id !== undefined && !runIdentity(receipt.run_id))
    )
        throw new Error("The server returned an invalid campaign command receipt.");
    return receipt;
}

// A failed response read may follow acceptance, so callers retain this exact key.
export async function submitCampaignCommand(
    campaignId: string,
    action: CampaignCommand,
    key: string | undefined,
    sourceRunId?: string,
    signal?: AbortSignal,
): Promise<Operation> {
    if (
        !identity(campaignId) ||
        (action !== "stop" && (!key || !/^[\x21-\x7e]{1,128}$/.test(key))) ||
        (action === "repeat" && (!sourceRunId || !identity(sourceRunId)))
    )
        throw new Error("Invalid campaign command identity.");
    if (action === "stop" && (!sourceRunId || !runIdentity(sourceRunId)))
        throw new Error("A valid run ID is required to stop this campaign.");
    const suffix =
        action === "repeat"
            ? `runs/${encodeURIComponent(sourceRunId!)}/repeat`
            : action === "stop"
              ? `stop?run_id=${encodeURIComponent(sourceRunId!)}`
              : action;
    // One deadline covers headers and the entire acceptance body; Stop uses only its run identity.
    return operationRead(async (signal) => {
        signal.throwIfAborted();
        const response = await apiFetch(`${API_BASE}/campaigns/${encodeURIComponent(campaignId)}/${suffix}`, {
            method: "POST",
            headers: action === "stop" ? {} : { "Idempotency-Key": key! },
            signal,
        });
        const operation = await acceptedOperation(
            response,
            (value) => readCampaignOperation(value, campaignId, action),
            "campaign command",
        );
        if (action === "stop" && operation.run_id !== undefined && operation.run_id !== sourceRunId)
            throw new Error("The server returned a different stopped run.");
        return operation;
    }, signal);
}

// Observation can time out or be abandoned without cancelling accepted work.
export function getCampaignOperation(
    campaignId: string,
    action: CampaignCommand,
    id: string,
    signal?: AbortSignal,
): Promise<Operation> {
    return getOperation(id, (value) => readCampaignOperation(value, campaignId, action, id), signal);
}

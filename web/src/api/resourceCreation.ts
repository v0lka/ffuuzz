import { API_BASE, apiFetch } from "./client";
import type { Operation } from "@/types/control-api.generated";
import { acceptedOperation, getOperation, operationRead, readOperation } from "./operationTransport";

export type ResourceCreationKind = "create_campaign" | "quick_create_campaign" | "start_crawl";
const context = (kind: ResourceCreationKind) => (kind === "start_crawl" ? "crawl start" : "campaign creation");
const uuid = (value: string) => /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(value);

// Creation receipts reserve a resource; completion still needs a separate resource read.
export function readCreationOperation(
    value: unknown,
    kind: ResourceCreationKind,
    id?: string,
    resourceId?: string,
): Operation {
    const receipt = readOperation(value, context(kind), id);
    if (
        receipt.kind !== kind ||
        (receipt.resource_id !== undefined && !uuid(receipt.resource_id)) ||
        (resourceId !== undefined && receipt.resource_id !== resourceId) ||
        (receipt.status === "COMPLETED" && !receipt.resource_id)
    )
        throw new Error(`The server returned an invalid ${context(kind)} receipt.`);
    delete receipt.run_id;
    return receipt;
}

export async function submitResourceCreation(
    kind: ResourceCreationKind,
    key: string,
    body: string,
    signal?: AbortSignal,
): Promise<Operation> {
    if (typeof key !== "string" || !/^[\x21-\x7e]{1,128}$/.test(key))
        throw new Error(`Invalid ${context(kind)} identity.`);
    const path = kind === "start_crawl" ? "/crawl" : `/campaigns${kind === "quick_create_campaign" ? "/quick" : ""}`;
    // The caller retains the exact request and key when this bounded acknowledgement is lost.
    return operationRead(
        async (signal) =>
            acceptedOperation(
                await apiFetch(`${API_BASE}${path}`, {
                    method: "POST",
                    headers: { "Content-Type": "application/json", "Idempotency-Key": key },
                    body,
                    signal,
                }),
                (value) => readCreationOperation(value, kind),
                context(kind),
            ),
        signal,
    );
}

export function getCreationOperation(
    kind: ResourceCreationKind,
    receipt: Operation,
    signal: AbortSignal,
): Promise<Operation> {
    return getOperation(
        receipt.id,
        (value) => readCreationOperation(value, kind, receipt.id, receipt.resource_id),
        signal,
    );
}

import {
    readGRPCDetail,
    readGRPCImport,
    readGRPCObject,
    readGRPCOperation,
    readGRPCPage,
    readGRPCSchema,
} from "./grpcSchemas";
import { matching } from "./schemas";
import { API_BASE, apiFetch, ApiClientError, get, parseApiErrorResponse, post } from "./client";
import { operationRead } from "./operationTransport";
import type { GRPCDetail, GRPCKind, GRPCObjectMap, GRPCOperation, GRPCPage, GRPCSchema } from "@/types/grpc";

// Protocol-specific routes never fall back to HTTP recordings or findings.
export const grpcPath = (kind: GRPCKind, id?: string) =>
    `${API_BASE}/grpc/${kind}s${id ? `/${encodeURIComponent(id)}` : ""}`;
export const listGRPC = <K extends GRPCKind>(
    kind: K,
    params: { limit: number; offset: number; campaign_id?: string },
    signal?: AbortSignal,
) => get<GRPCPage<GRPCObjectMap[K]>>(grpcPath(kind), params, signal, readGRPCPage(kind));
export const getGRPCObject = <K extends GRPCKind>(kind: K, id: string, signal?: AbortSignal) =>
    get<GRPCObjectMap[K]>(grpcPath(kind, id), undefined, signal, matching(readGRPCObject(kind), "id", id));
export const getGRPCSchema = (id: string, offset = 0, signal?: AbortSignal) =>
    get<GRPCSchema>(
        `${API_BASE}/grpc/schemas/${encodeURIComponent(id)}`,
        { limit: 50, offset },
        signal,
        matching(readGRPCSchema, "id", id),
    );
export const getGRPCOperation = (id: string, signal?: AbortSignal) =>
    get<GRPCOperation>(
        `${API_BASE}/operations/${encodeURIComponent(id)}`,
        undefined,
        signal,
        matching(readGRPCOperation, "id", id),
    );
export const importGRPCProto = (files: { name: string; content: string }[]) =>
    post(`${API_BASE}/recordings/import/proto`, { files }, readGRPCImport);
export const submitGRPCAction = (path: string, body: Record<string, unknown>) =>
    operationRead((signal) => post(`${API_BASE}${path}`, body, readGRPCOperation, signal));

// Raw values bypass the query cache and honor cancellation when a card closes.
export async function getGRPCDetail(
    kind: "recording" | "finding",
    id: string,
    raw: boolean,
    signal: AbortSignal,
): Promise<GRPCDetail> {
    const response = await apiFetch(`${grpcPath(kind, id)}/detail?raw=${raw}`, { signal, cache: "no-store" });
    if (!response.ok)
        throw new ApiClientError(response.status, await parseApiErrorResponse(response, "GRPC_DETAIL_FAILED"));
    const result = readGRPCDetail(await response.json());
    if (result.id !== id || result.kind !== kind)
        throw new Error("The server returned details for a different gRPC resource.");
    if (!raw && !result.redacted)
        throw new Error("The server returned private values without an explicit raw request. Preview withheld.");
    return result;
}

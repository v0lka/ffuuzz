import type { GRPCMethod, GRPCTLS } from "@/types/grpc";

// Fixed labels distinguish native status and streaming semantics from HTTP.
const statusNames = [
    "OK",
    "CANCELED",
    "UNKNOWN",
    "INVALID_ARGUMENT",
    "DEADLINE_EXCEEDED",
    "NOT_FOUND",
    "ALREADY_EXISTS",
    "PERMISSION_DENIED",
    "RESOURCE_EXHAUSTED",
    "FAILED_PRECONDITION",
    "ABORTED",
    "OUT_OF_RANGE",
    "UNIMPLEMENTED",
    "INTERNAL",
    "UNAVAILABLE",
    "DATA_LOSS",
    "UNAUTHENTICATED",
];
export const grpcStatus = (code: number) => `${statusNames[code] ?? "UNKNOWN"} (${code})`;
export const grpcShape = (method: Pick<GRPCMethod, "client_streaming" | "server_streaming">) =>
    method.client_streaming
        ? method.server_streaming
            ? "Bidirectional stream"
            : "Client stream"
        : method.server_streaming
          ? "Server stream"
          : "Unary";
export const grpcBytes = (value: string) => new TextEncoder().encode(value).length;
export const grpcIDPattern = "[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}";
export function validateGRPCID(value: string, label = "ID") {
    if (!new RegExp(`^${grpcIDPattern}$`).test(value)) throw new Error(`${label} must be a UUID.`);
}
export function validateGRPCTarget(value: string) {
    let url: URL;
    try {
        url = new URL(value);
    } catch {
        throw new Error("Use an HTTP(S) origin with a hostname and optional port.");
    }
    if (
        grpcBytes(value) > 2048 ||
        !["http:", "https:"].includes(url.protocol) ||
        !url.hostname ||
        url.username ||
        url.password ||
        url.search ||
        url.hash ||
        !["", "/"].includes(url.pathname) ||
        /[\s\\%?#]/.test(value)
    )
        throw new Error("Target must be an HTTP(S) origin without credentials, path, query or fragment.");
}
export function grpcMetadata(text: string): Record<string, string[]> {
    let value: unknown;
    try {
        value = JSON.parse(text);
    } catch {
        throw new Error("Metadata must be valid JSON with arrays of strings.");
    }
    if (!value || typeof value !== "object" || Array.isArray(value)) throw new Error("Metadata must be a JSON object.");
    const entries = Object.entries(value);
    if (entries.length > 64) throw new Error("At most 64 metadata keys are allowed.");
    let total = 0;
    for (const [name, items] of entries) {
        if (
            !/^[a-z0-9_.-]{1,128}$/.test(name) ||
            name.startsWith("grpc-") ||
            [
                "content-type",
                "content-length",
                "te",
                "connection",
                "host",
                "user-agent",
                "proxy-authorization",
                "keep-alive",
                "upgrade",
                "transfer-encoding",
            ].includes(name)
        )
            throw new Error("Use lowercase application metadata keys; transport headers are not allowed.");
        if (
            !Array.isArray(items) ||
            items.length < 1 ||
            items.length > 16 ||
            items.some((item) => typeof item !== "string")
        )
            throw new Error("Each metadata key needs 1–16 string values.");
        for (const item of items as string[]) {
            total += grpcBytes(name) + grpcBytes(item);
            if (total > 16384) throw new Error("Metadata exceeds 16 KiB.");
            if (name.endsWith("-bin")) {
                try {
                    if (btoa(atob(item)) !== item) throw new Error();
                } catch {
                    throw new Error("Binary metadata values must use padded base64.");
                }
            } else if (/[^\x20-\x7e]/.test(item)) throw new Error("Text metadata values must use printable ASCII.");
        }
    }
    return value as Record<string, string[]>;
}
export function validateGRPCTLS(tls: GRPCTLS, target?: string) {
    if (
        grpcBytes(tls.root_ca_pem ?? "") > 32768 ||
        grpcBytes(tls.client_cert_pem ?? "") > 32768 ||
        grpcBytes(tls.client_key_pem ?? "") > 16384
    )
        throw new Error("TLS material exceeds its limit: CA/certificate 32 KiB each, private key 16 KiB.");
    if (!!tls.client_cert_pem !== !!tls.client_key_pem)
        throw new Error("Provide both the client certificate and private key.");
    if (target?.startsWith("http:") && Object.values(tls).some(Boolean))
        throw new Error("Inline TLS material requires an HTTPS target.");
}
export function validateGRPCJSON(text: string, index: number) {
    if (grpcBytes(text) > 262144) throw new Error(`Message ${index + 1} exceeds 256 KiB of protobuf JSON.`);
    try {
        JSON.parse(text);
    } catch {
        throw new Error(`Message ${index + 1} must be valid protobuf JSON.`);
    }
}

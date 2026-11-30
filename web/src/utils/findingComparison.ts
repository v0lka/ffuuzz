import { decodeBase64Bytes, decodeBodyBytes, decodeBodyText } from "@/utils/body";
import type { ArtifactPayload, Finding, RequestData, ResponseData } from "@/types/api";
import type { DiffText } from "@/components/SideBySideDiff";

export interface ComparedMessage {
    metadata: DiffText;
    body: DiffText;
}
export interface FindingComparison {
    originalRequest?: ComparedMessage;
    candidateRequest?: ComparedMessage;
    originalResponse?: ComparedMessage;
    candidateResponse?: ComparedMessage;
    limitations: string[];
}
const headers = (value?: Record<string, string[]>) =>
    Object.entries(value ?? {})
        .sort(([a], [b]) => a.localeCompare(b))
        .flatMap(([key, values]) => values.map((value) => `${key}: ${value}`))
        .join("\n");

// Validate a split boundary character with bounded lookahead before omitting its bytes.
function decodePreviewPrefix(encoded: string, lookahead: string): ReturnType<typeof decodeBodyBytes> {
    try {
        let bytes = decodeBase64Bytes(encoded);
        let start = bytes.length - 1;
        while (start >= 0 && (bytes[start]! & 0xc0) === 0x80) start--;
        const lead = bytes[start] ?? 0;
        const width =
            lead >= 0xc2 && lead <= 0xdf ? 2 : lead >= 0xe0 && lead <= 0xef ? 3 : lead >= 0xf0 && lead <= 0xf4 ? 4 : 1;
        const captured = bytes.length - start;
        if (width > captured) {
            const extra = decodeBase64Bytes(lookahead),
                missing = width - captured;
            if (extra.length < missing) return { state: "invalid_encoding" };
            const character = new Uint8Array(width);
            character.set(bytes.subarray(start));
            character.set(extra.subarray(0, missing), captured);
            const checked = decodeBodyBytes(character);
            if (checked.state !== "text") return checked;
            bytes = bytes.subarray(0, start);
        }
        return decodeBodyBytes(bytes);
    } catch {
        return { state: "invalid_encoding" };
    }
}

// Bound decoding before allocating the full artifact body; binary stays explicit.
export function comparisonBody(body: Pick<RequestData, "body_b64" | "body_truncated">, source: string): DiffText {
    if (body.body_b64 === undefined)
        return {
            state: body.body_truncated ? "truncated_not_captured" : "empty_or_not_captured",
            source,
            truncated: body.body_truncated,
        };
    const encoded = body.body_b64.slice(0, 65536);
    const clipped = encoded.length < body.body_b64.length;
    const truncated = body.body_truncated || clipped;
    const decoded = clipped
        ? decodePreviewPrefix(encoded, body.body_b64.slice(encoded.length, encoded.length + 4))
        : decodeBodyText(encoded);
    if (decoded.state !== "text") {
        return { state: decoded.state === "binary" ? "binary" : "invalid_or_binary_encoding", source, truncated };
    }
    return {
        state: truncated ? "truncated" : decoded.text ? "available" : "empty",
        text: decoded.text,
        source,
        truncated,
    };
}
// An explicit empty query marker is part of the captured request target.
const request = (value: RequestData, source: string): ComparedMessage => ({
    metadata: {
        state: "available",
        source,
        text: `${value.method} ${value.path}${value.query || value.force_query ? `?${value.query ?? ""}` : ""}\n${headers(value.headers)}`,
    },
    body: comparisonBody(value, `${source}.body_b64`),
});
const response = (value: ResponseData, source: string): ComparedMessage => ({
    metadata: { state: "available", source, text: `HTTP ${value.status}\n${headers(value.headers)}` },
    body: comparisonBody(value, `${source}.body_b64`),
});

// Select the artifact's occurrence and retained control; mutable seed recordings are not a fallback.
export function buildFindingComparison(finding: Finding, artifact: ArtifactPayload): FindingComparison {
    const result: FindingComparison = { limitations: [] };
    if (
        (artifact.finding_id && artifact.finding_id !== finding.id) ||
        (artifact.campaign_id && artifact.campaign_id !== finding.campaign_id)
    ) {
        result.limitations.push("Artifact identity does not match this finding.");
        return result;
    }
    const index = artifact.matched_exchange_index ?? finding.details.exchange_index ?? 0;
    const entries = artifact.session?.entries ?? [];
    if (!Number.isInteger(index) || index < 0 || index >= entries.length) {
        result.limitations.push("The matched exchange is unavailable. No other exchange was substituted.");
        return result;
    }
    if (artifact.matched_exchange_index === undefined && finding.details.exchange_index === undefined)
        result.limitations.push(
            "Legacy artifact: the matched exchange index defaults to 0, as in the evidence contract.",
        );
    const candidate = entries[index]!;
    result.candidateRequest = request(candidate.request, `artifact.session.entries[${index}].request`);
    const minimized = artifact.minimization?.info?.changed === true;
    if (!minimized && candidate.response?.status > 0)
        result.candidateResponse = response(candidate.response, `artifact.session.entries[${index}].response`);
    if (minimized)
        result.limitations.push(
            "Request was minimized. Its attached historical response is not a response to the reduced request and is unavailable for this comparison.",
        );
    let control = artifact.formal_control_session,
        controlSource = "artifact.formal_control_session";
    if (finding.type === "TIMEOUT") {
        control = artifact.timeout_control_session;
        controlSource = "artifact.timeout_control_session";
    }
    if (finding.type === "SERVER_ERROR") {
        control = artifact.server_error_control_session;
        controlSource = "artifact.server_error_control_session";
    }
    const controlIndex = artifact.sequence_criterion?.control_index ?? index;
    const original = Number.isInteger(controlIndex) && controlIndex >= 0 ? control?.entries?.[controlIndex] : undefined;
    if (original) {
        result.originalRequest = request(original.request, `${controlSource}.entries[${controlIndex}].request`);
        if (original.response?.status > 0)
            result.originalResponse = response(original.response, `${controlSource}.entries[${controlIndex}].response`);
    } else
        result.limitations.push(
            "Original request unavailable: no matching control session is retained in this artifact.",
        );
    result.limitations.push(
        "Original responses are historical seed captures, not live control measurements. Use Finding evidence for live control observations.",
    );
    result.limitations.push(
        "Omitted body fields cannot distinguish an empty body from an uncaptured body. Content is shown only when captured.",
    );
    return result;
}

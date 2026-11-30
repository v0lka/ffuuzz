import { API_BASE, get, post } from "./client";
import type { LocalModelStatus, LocalModelSetup } from "@/types/control-api.generated";
import { array, boolean, decoder, integer, nonnegative, object, text } from "./validation";

const readStatus = decoder<LocalModelStatus>(
    "local model status",
    object({
        supported: boolean,
        models: array(object({ id: text, name: text, filename: text, sha256: text, bytes: integer })),
        runtime_version: text,
        state: text,
        completed_bytes: nonnegative,
        total_bytes: nonnegative,
        error_code: text,
        model_available: boolean,
        active_requests: nonnegative,
    }),
);

export type LocalModelPurpose = "chat" | "embeddings";
export const localModelKey = ["local-model"] as const;

function modelURL(purpose: LocalModelPurpose, action = "") {
    return `${API_BASE}/local-model${action}${purpose === "embeddings" ? "?purpose=embeddings" : ""}`;
}

export function getLocalModel(signal?: AbortSignal, purpose: LocalModelPurpose = "chat") {
    return get(modelURL(purpose), undefined, signal, readStatus);
}
export function prepareLocalModel(body: LocalModelSetup, purpose: LocalModelPurpose = "chat") {
    return post(modelURL(purpose, "/prepare"), body, readStatus);
}
export function cancelLocalModel(purpose: LocalModelPurpose = "chat") {
    return post(modelURL(purpose, "/cancel"), undefined, readStatus);
}
export function unloadLocalModel(purpose: LocalModelPurpose = "chat") {
    return post(modelURL(purpose, "/unload"), undefined, readStatus);
}

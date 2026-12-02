import type { ConfigResponse, ConfigUpdateRequest } from "@/types/api";

// Compare each editable leaf independently; false, zero and empty strings are updates.
export function configPatch(baseline: ConfigResponse, draft: ConfigUpdateRequest): ConfigUpdateRequest {
    const patch: Record<string, unknown> = { expected_revision: baseline.revision };
    for (const [field, value] of Object.entries(draft)) {
        if (field === "revision" || field === "expected_revision" || value === undefined) continue;
        if (field === "tls" || field === "cert_cache" || field === "llm" || field === "runtime") {
            const changed: Record<string, unknown> = {};
            for (const [key, next] of Object.entries(value as Record<string, unknown>)) {
                if (next === undefined || (field === "llm" && key === "api_key" && next === "")) continue;
                if (field === "llm" && key === "api_key") {
                    changed[key] = next;
                    continue;
                }
                if (next !== baseline[field][key as keyof (typeof baseline)[typeof field]]) changed[key] = next;
            }
            if (Object.keys(changed).length) patch[field] = changed;
        } else if (value !== baseline[field as keyof ConfigResponse]) patch[field] = value;
    }
    return patch as ConfigUpdateRequest;
}

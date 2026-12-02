import type { LLMConfigResponse } from "@/types/api";

export const localServerDefaults = {
    provider: "openai",
    base_url: "http://127.0.0.1:1234/v1",
    model: "openai/gpt-oss-20b",
    response_format: "text",
} as const;

// Validate connection drafts locally; only the server makes model requests.
export function localLLMSettingErrors(llm: LLMConfigResponse): Record<string, string> {
    const errors: Record<string, string> = {};
    if (llm.mode && !["external", "managed"].includes(llm.mode))
        errors["llm.mode"] = "Choose how FFUUZZ should run the model.";
    if (llm.mode === "managed") {
        if (llm.managed_model && llm.managed_model !== "qwen3.5-9b-q5_k_m")
            errors["llm.managed_model"] = "Choose a reviewed catalog model.";
        return errors;
    }
    if (llm.provider !== "openai")
        errors["llm.provider"] = "This saved provider is unsupported. Select the OpenAI-compatible protocol.";
    try {
        const input = llm.base_url || localServerDefaults.base_url;
        const url = new URL(input);
        if (
            !["http:", "https:"].includes(url.protocol) ||
            !url.hostname ||
            url.username ||
            url.password ||
            input.includes("?") ||
            input.includes("#") ||
            /\/\/[^/]*@/.test(input) ||
            /\s/u.test(input)
        )
            throw new Error();
    } catch {
        errors["llm.base_url"] = "Use an absolute model HTTP(S) URL without credentials, query or fragment.";
    }
    if (llm.enabled && !llm.model) errors["llm.model"] = "Enter the model identifier expected by your provider.";
    if (/[\s\p{Cc}]/u.test(llm.model) || new TextEncoder().encode(llm.model).length > 256)
        errors["llm.model"] = "Use a model name without whitespace or control characters, at most 256 UTF-8 bytes.";
    if (llm.response_format !== undefined && !["", "json_object", "json_schema", "text"].includes(llm.response_format))
        errors["llm.response_format"] = "Choose a supported JSON response format.";
    if (!["", "estimate", "llama_cpp"].includes(llm.context_preflight))
        errors["llm.context_preflight"] = "Choose estimate or llama.cpp exact checking.";
    if (!Number.isInteger(llm.max_tokens) || llm.max_tokens < 0 || llm.max_tokens > 32768)
        errors["llm.max_tokens"] = "Use an integer from 0 (default) to 32768.";
    if (!Number.isInteger(llm.context_tokens) || llm.context_tokens < 1 || llm.context_tokens > 2000000)
        errors["llm.context_tokens"] = "Use an integer from 1 to 2000000.";
    else if (llm.context_tokens <= (llm.max_tokens || 4096))
        errors["llm.context_tokens"] =
            "Context tokens must exceed maximum response tokens (4096 when Max Tokens is 0).";
    return errors;
}

// Validate changed leaves and activation dependencies without resolving saved file references.
export function localLLMPatchErrors(baseline: LLMConfigResponse, draft: LLMConfigResponse): Record<string, string> {
    const changed = (field: keyof LLMConfigResponse) => baseline[field] !== draft[field];
    const connectionChanged = changed("provider") || changed("base_url") || (changed("enabled") && draft.enabled);
    const tokenLimitsChanged =
        changed("context_tokens") || changed("max_tokens") || (changed("enabled") && draft.enabled);
    return Object.fromEntries(
        Object.entries(localLLMSettingErrors(draft)).filter(([path]) => {
            const field = path.slice(4) as keyof LLMConfigResponse;
            if (changed(field)) return true;
            if (tokenLimitsChanged && (field === "context_tokens" || field === "max_tokens")) return true;
            const saved = baseline[field];
            if (typeof saved === "string" && /\$(?:\{[^}]+\}|[A-Za-z_][A-Za-z0-9_]*)/.test(saved)) return false;
            return (
                connectionChanged &&
                (field === "provider" || field === "base_url" || (field === "model" && draft.enabled))
            );
        }),
    );
}

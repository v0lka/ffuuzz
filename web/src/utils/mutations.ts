import type { MutationCategory, MutationConfig } from "@/types/api";

export function effectiveOperators(category: MutationCategory, config: MutationConfig): string[] {
    const selected = category.operators_field ? (config[category.operators_field] as string[] | undefined) : undefined;
    if (selected?.length) return selected;
    if (category.id === "seq") {
        if (config.state_machine) return category.exploration_operators ?? [];
        if (config.dependency_inference) return category.inference_operators ?? [];
        return category.default_operators;
    }
    return category.operators.filter((op) => !op.requires?.some((key) => !config[key])).map((op) => op.name);
}

export function toggleMutationOperator(
    category: MutationCategory,
    config: MutationConfig,
    name: string,
): MutationConfig {
    if (!category.operators_field) return config;
    const selected = effectiveOperators(category, config);
    const next = selected.includes(name) ? selected.filter((op) => op !== name) : [...selected, name];
    // Empty lists mean defaults in CampaignConfig. Disable the category to express none.
    if (category.id === "seq" && !next.length)
        return {
            ...config,
            sequence: false,
            dependency_inference: false,
            state_machine: false,
            state_machine_limits: undefined,
            sequence_operators: undefined,
        };
    if (category.id === "seq" && name === "state_explore" && !next.includes(name))
        return { ...config, state_machine: false, state_machine_limits: undefined, sequence_operators: next };
    return {
        ...config,
        [category.enabled_field]: next.length > 0,
        [category.operators_field]: next.length ? next : undefined,
    };
}

export interface HeaderDictionaryFile {
    global?: Record<string, string[]>;
    endpoints?: Record<string, Record<string, string[]>>;
}
export function parseHeaderDictionary(text: string): HeaderDictionaryFile {
    if (!text.trim()) return {};
    if (new TextEncoder().encode(text).length > 256 * 1024) throw new Error("Dictionary must fit within 256 KiB.");
    const value: unknown = JSON.parse(text);
    const object = (v: unknown): v is Record<string, unknown> => !!v && typeof v === "object" && !Array.isArray(v);
    const headers = (v: unknown) => {
        if (!object(v)) throw new Error("Header dictionaries must be objects.");
        for (const [key, values] of Object.entries(v)) {
            if (
                !/^[!#$%&'*+.^_`|~0-9A-Za-z-]+$/.test(key) ||
                !Array.isArray(values) ||
                !values.every((item) => typeof item === "string")
            ) {
                throw new Error("Each header must have a valid name and an array of string values.");
            }
        }
    };
    if (!object(value) || Object.keys(value).some((key) => key !== "global" && key !== "endpoints"))
        throw new Error('Use the JSON fields "global" and "endpoints".');
    if (value.global !== undefined) headers(value.global);
    if (value.endpoints !== undefined) {
        if (!object(value.endpoints)) throw new Error("Endpoints must map exact request paths to header dictionaries.");
        for (const [path, dict] of Object.entries(value.endpoints)) {
            if (!path.startsWith("/") || path.length > 2048)
                throw new Error("Endpoint keys must be request paths starting with / (max 2048 characters).");
            headers(dict);
        }
    }
    return value as HeaderDictionaryFile;
}

import { useEffect, useRef, useState } from "react";
import { useMutationCatalog } from "@/hooks/queries";
import type { MutationConfig } from "@/types/api";
import { effectiveOperators, parseHeaderDictionary, toggleMutationOperator } from "@/utils/mutations";
import { ErrorAlert } from "./ErrorAlert";
import { CampaignLLMMutationFields } from "./CampaignLLMMutationFields";

interface Props {
    config: MutationConfig;
    onChange: (config: MutationConfig) => void;
    onError: (message: string) => void;
}

const flags: { key: keyof MutationConfig; label: string }[] = [
    { key: "combine_mutations", label: "Combine mutations in one request" },
    { key: "allow_malformed_uri", label: "Allow malformed URI encoding" },
    { key: "allow_malformed_headers", label: "Allow conflicting HTTP/1 headers" },
    { key: "allow_malformed_json", label: "Allow malformed JSON numbers" },
    { key: "allow_malformed_multipart", label: "Allow malformed multipart syntax" },
    { key: "allow_malformed_encoding", label: "Allow malformed byte encodings" },
    { key: "dependency_inference", label: "Infer sequence dependencies" },
    { key: "state_machine", label: "Explore sequence state machine" },
];

export function MutationSettings({ config, onChange, onError }: Props) {
    const catalog = useMutationCatalog();
    const [dictionary, setDictionary] = useState(() =>
        config.header_dictionary || config.header_endpoint_dictionary
            ? JSON.stringify(
                  { global: config.header_dictionary ?? {}, endpoints: config.header_endpoint_dictionary ?? {} },
                  null,
                  2,
              )
            : "",
    );
    const [dictionaryError, setDictionaryError] = useState("");
    const reader = useRef<FileReader | null>(null);
    const latest = useRef({ config, onChange });
    latest.current = { config, onChange };
    useEffect(() => () => reader.current?.abort(), []);
    const update = <K extends keyof MutationConfig>(key: K, value: MutationConfig[K]) =>
        onChange({ ...config, [key]: value });
    const changeDictionary = (text: string) => {
        setDictionary(text);
        try {
            const parsed = parseHeaderDictionary(text);
            latest.current.onChange({
                ...latest.current.config,
                header_dictionary: parsed.global,
                header_endpoint_dictionary: parsed.endpoints,
            });
            setDictionaryError("");
            onError("");
        } catch (err) {
            const message = err instanceof Error ? err.message : "Invalid dictionary JSON.";
            setDictionaryError(message);
            onError(message);
        }
    };
    const changeFlag = (key: keyof MutationConfig, enabled: boolean) => {
        const next: MutationConfig = { ...config, [key]: enabled };
        if (key === "state_machine" && enabled) {
            next.sequence = true;
            next.dependency_inference = true;
        }
        if (key === "dependency_inference" && enabled) next.sequence = true;
        if (key === "dependency_inference" && !enabled) next.state_machine = false;
        if (!next.state_machine) next.state_machine_limits = undefined;
        if (!enabled) {
            for (const category of catalog.data?.categories ?? []) {
                if (!category.operators_field) continue;
                const selection = config[category.operators_field] as string[] | undefined;
                if (!selection?.length) continue;
                const available = selection.filter(
                    (name) =>
                        !category.operators
                            .find((op) => op.name === name)
                            ?.requires?.some((requirement) => !next[requirement]),
                );
                if (available.length !== selection.length) {
                    Object.assign(next, {
                        [category.operators_field]: available.length ? available : undefined,
                        [category.enabled_field]: available.length > 0,
                    });
                }
            }
        }
        if (
            key === "state_machine" &&
            enabled &&
            next.sequence_operators?.length &&
            !next.sequence_operators.includes("state_explore")
        )
            next.sequence_operators = [...next.sequence_operators, "state_explore"];
        onChange(next);
    };

    return (
        <div className="card bg-base-200">
            <div className="card-body p-4 space-y-4">
                <h3 className="font-semibold">Mutations</h3>
                <p className="text-xs opacity-70">
                    One targeted mutation per request by default. Primitive body mutations require explicit selection.
                    Operators come from this server.
                </p>
                {catalog.isLoading && <p role="status">Loading mutation catalog…</p>}
                {catalog.error && (
                    <>
                        <ErrorAlert message="Could not load the mutation catalog" />
                        <button
                            type="button"
                            className="btn btn-sm"
                            onClick={() => {
                                void catalog.refetch();
                            }}
                        >
                            Retry catalog
                        </button>
                    </>
                )}
                <div className="space-y-2">
                    {catalog.data?.categories.map((category) => {
                        // LLM configuration is nested and has no per-operator selection array.
                        if (category.id === "llm")
                            return (
                                <CampaignLLMMutationFields
                                    key={category.id}
                                    config={config.llm}
                                    onChange={(llm) => update("llm", llm)}
                                />
                            );
                        if (category.enabled_field === "llm.enabled") return null;
                        const enabledField = category.enabled_field;
                        const enabled = !!config[enabledField];
                        const selected = effectiveOperators(category, config);
                        const known = new Set(category.operators.map((op) => op.name));
                        return (
                            <details key={category.id} className="border border-base-300 rounded-box p-3">
                                <summary className="flex items-center gap-3 cursor-pointer">
                                    <input
                                        aria-label={category.label}
                                        type="checkbox"
                                        className="toggle toggle-sm"
                                        checked={enabled}
                                        onClick={(e) => e.stopPropagation()}
                                        onChange={(e) => {
                                            if (category.enabled_field === "sequence" && !e.target.checked)
                                                onChange({
                                                    ...config,
                                                    sequence: false,
                                                    dependency_inference: false,
                                                    state_machine: false,
                                                    state_machine_limits: undefined,
                                                    sequence_operators: undefined,
                                                });
                                            else update(enabledField, e.target.checked);
                                        }}
                                    />
                                    <span className="font-medium text-sm">{category.label}</span>
                                    <span className="text-xs opacity-60 ml-auto">
                                        {enabled ? `${selected.length} operators` : "Off"}
                                    </span>
                                </summary>
                                <div className="mt-3 space-y-2">
                                    {!category.operators_field && (
                                        <p className="text-xs opacity-70">
                                            Uses OpenAPI schema hints when available; no per-operator filter.
                                        </p>
                                    )}
                                    {category.operators.map((op) => {
                                        const missing = op.requires?.filter((key) => !config[key]) ?? [];
                                        return (
                                            <label key={op.name} className="flex items-start gap-2 text-xs">
                                                <input
                                                    type="checkbox"
                                                    className="checkbox checkbox-xs"
                                                    aria-label={`${category.label}: ${op.name}`}
                                                    checked={enabled && selected.includes(op.name)}
                                                    disabled={
                                                        !enabled || !category.operators_field || missing.length > 0
                                                    }
                                                    onChange={() =>
                                                        onChange(toggleMutationOperator(category, config, op.name))
                                                    }
                                                />
                                                <span className="break-all">
                                                    {op.name.replace(/_/g, " ")}
                                                    {missing.length > 0 && (
                                                        <span className="block opacity-60">
                                                            Requires{" "}
                                                            {missing
                                                                .map(
                                                                    (key) =>
                                                                        flags.find((flag) => flag.key === key)?.label ??
                                                                        (key === "grammar_bnf"
                                                                            ? "Custom BNF grammar"
                                                                            : key.replace(/_/g, " ")),
                                                                )
                                                                .join(", ")}
                                                        </span>
                                                    )}
                                                </span>
                                            </label>
                                        );
                                    })}
                                    {selected
                                        .filter((name) => !known.has(name))
                                        .map((name) => (
                                            <label key={name} className="flex items-center gap-2 text-xs text-warning">
                                                <input
                                                    aria-label={`Remove unknown operator ${name}`}
                                                    type="checkbox"
                                                    checked
                                                    onChange={() =>
                                                        onChange(toggleMutationOperator(category, config, name))
                                                    }
                                                />
                                                Unknown operator: {name}
                                            </label>
                                        ))}
                                    {category.operators_field && (
                                        <button
                                            type="button"
                                            className="btn btn-ghost btn-xs"
                                            onClick={() =>
                                                onChange({
                                                    ...config,
                                                    [category.enabled_field]: true,
                                                    [category.operators_field!]: undefined,
                                                })
                                            }
                                        >
                                            Use defaults
                                        </button>
                                    )}
                                </div>
                            </details>
                        );
                    })}
                </div>
                {/* Saved LLM drafts stay editable if the catalog temporarily omits their category. */}
                {config.llm && !catalog.data?.categories.some((category) => category.id === "llm") && (
                    <CampaignLLMMutationFields config={config.llm} onChange={(llm) => update("llm", llm)} />
                )}
                <label className="text-sm space-y-2 block">
                    Intensity: {config.intensity.toFixed(1)}
                    <input
                        aria-label="Mutation intensity"
                        type="range"
                        min="0"
                        max="1"
                        step="0.1"
                        className="range range-sm"
                        value={config.intensity}
                        onChange={(e) => update("intensity", Number(e.target.value))}
                    />
                </label>
                <details className="border-t border-base-300 pt-3">
                    <summary className="font-medium text-sm cursor-pointer">
                        Payload modes and sequence dependencies
                    </summary>
                    <div className="space-y-2 mt-3">
                        {flags.map((flag) => (
                            <label key={flag.key} className="flex items-center gap-2 text-sm">
                                <input
                                    type="checkbox"
                                    className="checkbox checkbox-sm"
                                    checked={!!config[flag.key]}
                                    onChange={(e) => changeFlag(flag.key, e.target.checked)}
                                />
                                {flag.label}
                            </label>
                        ))}
                    </div>
                </details>
                <details className="border-t border-base-300 pt-3">
                    <summary className="font-medium text-sm cursor-pointer">
                        Mutation limits and protocol options
                    </summary>
                    <div className="grid sm:grid-cols-2 gap-3 mt-3">
                        {(
                            [
                                ["max_body_len", "Body bytes (0 = 1 MiB)", 16 * 1024 * 1024],
                                ["max_url_len", "URL bytes (0 = 8192)"],
                                ["max_header_len", "Header value bytes (0 = 8192)"],
                                ["max_sequence_len", "Sequence steps (0 = server default)"],
                                ["graphql_max_depth", "GraphQL depth (0 = default)", 64],
                                ["graphql_max_aliases", "GraphQL aliases (0 = default)", 64],
                                ["graphql_max_batch", "GraphQL batch (0 = default)", 16],
                            ] as const
                        ).map(([key, label, max]) => (
                            <label key={key} className="text-xs">
                                {label}
                                <input
                                    aria-label={label}
                                    type="number"
                                    min={0}
                                    max={max}
                                    step={1}
                                    className="input input-bordered input-sm w-full mt-1"
                                    value={config[key] ?? 0}
                                    onChange={(e) => update(key, Number(e.target.value))}
                                />
                            </label>
                        ))}
                        <label className="text-xs sm:col-span-2">
                            XML XXE URI
                            <input
                                aria-label="XML XXE URI"
                                className="input input-bordered input-sm w-full mt-1"
                                value={config.xml_xxe_uri ?? ""}
                                onChange={(e) => update("xml_xxe_uri", e.target.value)}
                                placeholder="Server default if empty"
                            />
                        </label>
                        <label className="text-xs">
                            JWT HMAC test key
                            <input
                                type="password"
                                autoComplete="off"
                                aria-label="JWT HMAC test key"
                                className="input input-bordered input-sm w-full mt-1"
                                value={config.auth_hmac_key ?? ""}
                                onChange={(e) => update("auth_hmac_key", e.target.value)}
                            />
                        </label>
                        <label className="text-xs">
                            JWT confusion test key
                            <textarea
                                aria-label="JWT confusion test key"
                                className="textarea textarea-bordered w-full mt-1"
                                value={config.auth_confusion_key ?? ""}
                                onChange={(e) => update("auth_confusion_key", e.target.value)}
                            />
                        </label>
                        <label className="text-xs sm:col-span-2">
                            Custom BNF grammar
                            <textarea
                                aria-label="Custom BNF grammar"
                                className="textarea textarea-bordered w-full mt-1 font-mono"
                                value={config.grammar_bnf ?? ""}
                                onChange={(e) => update("grammar_bnf", e.target.value)}
                            />
                        </label>
                        <label className="text-xs">
                            Grammar start rule
                            <input
                                aria-label="Grammar start rule"
                                className="input input-bordered input-sm w-full mt-1"
                                value={config.grammar_start ?? ""}
                                placeholder="start"
                                onChange={(e) => update("grammar_start", e.target.value)}
                            />
                        </label>
                    </div>
                </details>
                <details className="border-t border-base-300 pt-3">
                    <summary className="font-medium text-sm cursor-pointer">Header dictionaries</summary>
                    <p className="text-xs opacity-70 mt-3">
                        Global values and values for exact request paths. Load a JSON file to replace the editor
                        contents. Values are saved inside the campaign; useful corpus headers are also extracted by the
                        engine.
                    </p>
                    <input
                        aria-label="Load header dictionary JSON"
                        type="file"
                        accept=".json,application/json"
                        className="file-input file-input-sm w-full mt-3"
                        onChange={(e) => {
                            const file = e.target.files?.[0];
                            reader.current?.abort();
                            if (!file) return;
                            if (file.size > 256 * 1024) {
                                setDictionaryError("Dictionary must fit within 256 KiB.");
                                onError("Dictionary must fit within 256 KiB.");
                                return;
                            }
                            const current = new FileReader();
                            reader.current = current;
                            current.onload = () => changeDictionary(String(current.result));
                            current.onerror = () => {
                                setDictionaryError("Could not read dictionary file.");
                                onError("Could not read dictionary file.");
                            };
                            current.readAsText(file);
                        }}
                    />
                    <textarea
                        aria-label="Header dictionary JSON"
                        className="textarea textarea-bordered w-full font-mono text-xs mt-3"
                        rows={7}
                        value={dictionary}
                        placeholder={
                            '{ "global": { "X-Test": ["value"] }, "endpoints": { "/api/users": { "X-Test": ["other"] } } }'
                        }
                        onChange={(e) => {
                            reader.current?.abort();
                            changeDictionary(e.target.value);
                        }}
                    />
                    {dictionaryError && (
                        <p role="alert" className="text-error text-xs">
                            {dictionaryError}
                        </p>
                    )}
                </details>
            </div>
        </div>
    );
}

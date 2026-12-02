import type { ConfigResponse } from "@/types/api";
import { localServerDefaults } from "@/utils/localLLM";
import {
    ConfigField,
    ConfigSection,
    NumberField,
    PasswordField,
    SelectField,
    TextField,
    ToggleField,
} from "./ConfigFields";
import { EmbeddingModelSettings, LocalModelSettings } from "./LocalModelSettings";

export function ConfigModelsSection({
    llm,
    onChange,
    displayErrors,
    removeAPIKey,
    onToggleAPIKeyRemoval,
    onCancelAPIKeyRemoval,
    llmApiKeySet,
    validatePositive,
}: {
    llm: ConfigResponse["llm"];
    onChange: <K extends keyof ConfigResponse["llm"]>(field: K, value: ConfigResponse["llm"][K]) => void;
    displayErrors: Record<string, string>;
    removeAPIKey: boolean;
    onToggleAPIKeyRemoval: () => void;
    onCancelAPIKeyRemoval: () => void;
    llmApiKeySet: boolean;
    validatePositive: (field: string, value: number, minimum?: number) => void;
}) {
    return (
        <section id="settings-models" aria-labelledby="settings-models-title" className="ff-settings-section space-y-5">
            <div>
                <h2 id="settings-models-title" className="text-lg font-semibold">
                    Models
                </h2>
                <p className="text-sm opacity-70 mt-1">
                    Choose a local connection and prepare the FFUUZZ engine when needed.
                </p>
            </div>
            {/* Preparation is explicit in Settings; opening the app performs no setup. */}
            <EmbeddingModelSettings />
            <ConfigSection title="AI connection">
                <p className="md:col-span-2 text-sm opacity-70">
                    Choose the FFUUZZ engine or a local or cloud OpenAI-compatible server. Saving changes takes effect
                    after a FFUUZZ restart.
                </p>
                <ConfigField label="Enabled" helper="Enable the selected model for AI features after restart">
                    <ToggleField
                        label="Enable AI"
                        checked={llm.enabled}
                        onChange={(enabled) => onChange("enabled", enabled)}
                    />
                </ConfigField>
                <ConfigField
                    label="Run model with"
                    helper="The FFUUZZ engine starts automatically when needed. An external server is started and managed by you."
                >
                    <SelectField
                        label="Model execution mode"
                        value={llm.mode || "external"}
                        onChange={(mode) => {
                            onChange("mode", mode);
                        }}
                        options={[
                            { value: "managed", label: "FFUUZZ engine (recommended)" },
                            { value: "external", label: "External server" },
                        ]}
                        error={displayErrors["llm.mode"]}
                    />
                </ConfigField>
                {removeAPIKey && llm.mode === "managed" && (
                    <div className="md:col-span-2 text-sm space-y-2" role="status">
                        <p>The external server key will be removed from saved settings when you save.</p>
                        <button type="button" className="btn btn-outline btn-sm" onClick={onCancelAPIKeyRemoval}>
                            Cancel key removal
                        </button>
                    </div>
                )}
                {llm.mode === "managed" ? (
                    <>
                        <ConfigField
                            label="Model"
                            helper="Reviewed model profile: context 16384, response 2048 tokens, one request at a time, thinking off."
                        >
                            <SelectField
                                label="Reviewed model"
                                value={llm.managed_model || "qwen3.5-9b-q5_k_m"}
                                onChange={(managed_model) => onChange("managed_model", managed_model)}
                                options={[{ value: "qwen3.5-9b-q5_k_m", label: "Qwen3.5-9B · Q5_K_M" }]}
                            />
                        </ConfigField>
                        <p className="md:col-span-2 text-sm">
                            Prepare the model in the separate panel below. The engine starts when an AI action needs it.
                            Saving or viewing settings never starts a task.
                        </p>
                        <div className="md:col-span-2">
                            <LocalModelSettings />
                        </div>
                    </>
                ) : (
                    <>
                        <ConfigField
                            label="Provider"
                            helper="OpenAI-compatible protocol."
                            error={displayErrors["llm.provider"]}
                        >
                            <SelectField
                                label="LLM provider"
                                value={llm.provider}
                                onChange={(provider) => onChange("provider", provider)}
                                options={[
                                    ...(llm.provider !== "openai"
                                        ? [
                                              {
                                                  value: llm.provider,
                                                  label: `Unsupported saved provider: ${llm.provider || "empty"}`,
                                                  disabled: true,
                                              },
                                          ]
                                        : []),
                                    { value: "openai", label: "OpenAI-compatible server" },
                                ]}
                                error={displayErrors["llm.provider"]}
                            />
                        </ConfigField>
                        <ConfigField
                            label="API Key"
                            helper={`Set a key if your server requires authentication.${llmApiKeySet ? " Leaving this field blank keeps the saved key. Use the separate action below to remove it." : ""}`}
                            error={displayErrors["llm.api_key"]}
                        >
                            <PasswordField
                                value={llm.api_key}
                                onChange={(value) => onChange("api_key", value)}
                                apiKeySet={llmApiKeySet && !removeAPIKey}
                                disabled={removeAPIKey}
                                optional
                                error={displayErrors["llm.api_key"]}
                            />
                            {llmApiKeySet && (
                                <div className="mt-2 space-y-2">
                                    <button
                                        type="button"
                                        className="btn btn-outline btn-sm"
                                        aria-pressed={removeAPIKey}
                                        onClick={onToggleAPIKeyRemoval}
                                    >
                                        {removeAPIKey ? "Cancel key removal" : "Remove saved key"}
                                    </button>
                                    {removeAPIKey && (
                                        <p role="status" className="text-xs">
                                            Choose Save Configuration to remove the key from saved settings. The change
                                            takes effect after restart. A key set through an environment variable or a
                                            command-line option takes precedence.
                                        </p>
                                    )}
                                </div>
                            )}
                        </ConfigField>
                        <ConfigField
                            label="Base URL"
                            helper={`Local or cloud OpenAI-compatible endpoint. Leave blank for ${localServerDefaults.base_url}.`}
                            error={displayErrors["llm.base_url"]}
                        >
                            <TextField
                                label="LLM base URL"
                                value={llm.base_url}
                                onChange={(base_url) => onChange("base_url", base_url)}
                                placeholder={localServerDefaults.base_url}
                                error={displayErrors["llm.base_url"]}
                            />
                        </ConfigField>
                        <ConfigField
                            label="Model"
                            helper="Exact model identifier provided by your local or cloud server."
                            error={displayErrors["llm.model"]}
                        >
                            <TextField
                                label="LLM model"
                                value={llm.model}
                                onChange={(model) => onChange("model", model)}
                                placeholder={localServerDefaults.model}
                                required={llm.enabled}
                                error={displayErrors["llm.model"]}
                            />
                        </ConfigField>
                        {/* Missing legacy values keep their wire representation until explicitly edited. */}
                        <ConfigField
                            label="Structured response format"
                            helper="JSON by instruction is the local default. JSON object and JSON schema remain available when supported by the loaded model. Responses still pass strict local JSON validation."
                            error={displayErrors["llm.response_format"]}
                        >
                            <SelectField
                                label="LLM structured response format"
                                value={llm.response_format || "text"}
                                onChange={(response_format) => {
                                    if (
                                        response_format === "json_object" ||
                                        response_format === "json_schema" ||
                                        response_format === "text"
                                    )
                                        onChange("response_format", response_format);
                                }}
                                options={[
                                    { value: "text", label: "JSON by instruction (default)" },
                                    { value: "json_object", label: "JSON object" },
                                    { value: "json_schema", label: "JSON schema (server-enforced)" },
                                ]}
                                error={displayErrors["llm.response_format"]}
                            />
                        </ConfigField>
                        <ConfigField
                            label="Max Tokens"
                            helper="Max tokens in LLM response (0 uses the default)"
                            error={displayErrors["llm.max_tokens"]}
                        >
                            <NumberField
                                label="LLM Max Tokens"
                                value={llm.max_tokens}
                                onChange={(v) => onChange("max_tokens", v)}
                                onBlur={() => validatePositive("llm.max_tokens", llm.max_tokens, 0)}
                                error={displayErrors["llm.max_tokens"]}
                                min={0}
                                max={32768}
                            />
                        </ConfigField>
                        <ConfigField
                            label="Loaded Model Context"
                            helper="Match the context window supported by your selected model. This setting does not resize the model or increase it automatically. Changes apply after a FFUUZZ restart."
                            error={displayErrors["llm.context_tokens"]}
                        >
                            <NumberField
                                label="LLM context tokens"
                                value={llm.context_tokens}
                                onChange={(context_tokens) => onChange("context_tokens", context_tokens)}
                                error={displayErrors["llm.context_tokens"]}
                                min={1}
                                max={2000000}
                            />
                        </ConfigField>
                        <ConfigField
                            label="Autopilot Context Check"
                            helper="Applies to autopilot model calls after restart. Exact checking requires a compatible llama.cpp server; an unavailable check stops the call without switching to estimates."
                            error={displayErrors["llm.context_preflight"]}
                        >
                            <SelectField
                                label="LLM context preflight"
                                value={llm.context_preflight || "estimate"}
                                onChange={(context_preflight) => onChange("context_preflight", context_preflight)}
                                error={displayErrors["llm.context_preflight"]}
                                options={[
                                    { value: "estimate", label: "Estimate (default)" },
                                    { value: "llama_cpp", label: "llama.cpp exact" },
                                ]}
                            />
                        </ConfigField>
                        <ConfigField
                            label="Timeout"
                            helper="Per LLM API call timeout"
                            error={displayErrors["llm.timeout"]}
                        >
                            <TextField
                                label="LLM Timeout"
                                value={llm.timeout}
                                onChange={(v) => onChange("timeout", v)}
                                error={displayErrors["llm.timeout"]}
                            />
                        </ConfigField>
                    </>
                )}
            </ConfigSection>
        </section>
    );
}
